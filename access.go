package main

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	// El usuario es ".*" codicioso a propósito: un atacante puede usar un nombre
	// como "x from 1.2.3.4 port 1" y la IP real siempre es la última.
	reAccepted   = regexp.MustCompile(`^Accepted (\S+) for (.*) from (\S+) port (\d+)`)
	reFailed     = regexp.MustCompile(`^Failed (\S+) for (invalid user )?(.*) from (\S+) port (\d+)`)
	rePreauth    = regexp.MustCompile(`^(?:Connection (?:closed|reset) by|Disconnected from) (invalid|authenticating) user (.*) (\S+) port (\d+) \[preauth\]`)
	reDisconnect = regexp.MustCompile(`^Disconnected from user (.*) (\S+) port (\d+)`)
	rePamOpen    = regexp.MustCompile(`^pam_\w+\([^)]*:session\): session opened for user ([^\s(]+)(?:\(uid=\d+\))?(?: by ([^\s(]*))?`)
	rePamClose   = regexp.MustCompile(`^pam_\w+\([^)]*:session\): session closed for user (\S+)`)
	rePamFail    = regexp.MustCompile(`authentication failure;.*?rhost=(\S*)(?:\s+user=(\S+))?`)
	reSudo       = regexp.MustCompile(`^\s*(\S+) : (.*?)(?:TTY=.*?)?USER=(\S+) ;.*?COMMAND=(.*)$`)
)

// accessParser convierte mensajes de autenticación en eventos. Guarda un poco de
// estado para asociar el cierre de sesión con su IP y no contar dos veces un fallo.
type accessParser struct {
	pam      bool              // en Linux el cierre fiable lo da PAM
	sessions map[string]Access // pid -> acceso
	failed   map[string]bool   // ip:puerto con fallo ya contado
}

func newAccessParser(pam bool) *accessParser {
	return &accessParser{pam: pam, sessions: map[string]Access{}, failed: map[string]bool{}}
}

func (p *accessParser) event(a Access, level, msg string) *LogEntry {
	return &LogEntry{Kind: KindAccess, Level: level, Source: a.Service, Message: msg, Access: &a}
}

func (p *accessParser) markFailed(k string) {
	if len(p.failed) > 10000 {
		p.failed = map[string]bool{}
	}
	p.failed[k] = true
}

// parse devuelve nil si el mensaje no es un evento de acceso relevante.
func (p *accessParser) parse(ident, pid, msg string) *LogEntry {
	switch ident {
	case "sshd", "sshd-session", "sshd-auth":
		return p.ssh(pid, msg)
	case "sudo":
		return p.sudo(msg)
	case "su", "login", "xrdp-sesman", "cockpit-session":
		return p.pamService(ident, pid, msg)
	case "useradd", "userdel", "usermod", "groupadd", "groupdel", "gpasswd", "passwd", "chpasswd":
		if strings.Contains(msg, "session opened") || strings.Contains(msg, "session closed") {
			return nil
		}
		return p.event(Access{Service: ident, Action: ActAccount}, "warning", "Cambio de cuentas: "+msg)
	}
	return nil
}

func (p *accessParser) ssh(pid, msg string) *LogEntry {
	if m := reAccepted.FindStringSubmatch(msg); m != nil {
		a := Access{Service: "SSH", Action: ActLogin, User: m[2], IP: m[3], Method: m[1]}
		if pid != "" {
			if len(p.sessions) > 10000 {
				p.sessions = map[string]Access{}
			}
			p.sessions[pid] = a
		}
		return p.event(a, "info", fmt.Sprintf("Acceso SSH de %s desde %s (%s)", a.User, a.IP, a.Method))
	}
	if m := reFailed.FindStringSubmatch(msg); m != nil {
		p.markFailed(m[4] + ":" + m[5])
		what := "Fallo de autenticación"
		if m[2] != "" {
			what = "Usuario inexistente"
		}
		a := Access{Service: "SSH", Action: ActFailure, User: m[3], IP: m[4], Method: m[1]}
		return p.event(a, "warning", fmt.Sprintf("%s: %s desde %s (%s)", what, a.User, a.IP, a.Method))
	}
	if m := rePreauth.FindStringSubmatch(msg); m != nil {
		// Con solo-clave-pública sshd no registra "Failed ...", solo esta línea.
		k := m[3] + ":" + m[4]
		if p.failed[k] {
			delete(p.failed, k)
			return nil
		}
		a := Access{Service: "SSH", Action: ActFailure, User: m[2], IP: m[3]}
		return p.event(a, "warning", fmt.Sprintf("Conexión sin autenticar: %s desde %s", a.User, a.IP))
	}
	if m := reDisconnect.FindStringSubmatch(msg); m != nil && !p.pam {
		a := Access{Service: "SSH", Action: ActLogout, User: m[1], IP: m[2]}
		return p.event(a, "info", fmt.Sprintf("Fin de sesión SSH de %s desde %s", a.User, a.IP))
	}
	if m := rePamClose.FindStringSubmatch(msg); m != nil && p.pam {
		a := p.sessions[pid]
		delete(p.sessions, pid)
		a.Service, a.Action, a.User = "SSH", ActLogout, m[1]
		text := "Fin de sesión SSH de " + a.User
		if a.IP != "" {
			text += " desde " + a.IP
		}
		return p.event(a, "info", text)
	}
	return nil
}

func (p *accessParser) sudo(msg string) *LogEntry {
	m := reSudo.FindStringSubmatch(msg)
	if m == nil {
		return nil
	}
	reason := strings.Trim(m[2], " ;")
	a := Access{Service: "sudo", Action: ActPrivilege, User: m[1]}
	if reason != "" { // "3 incorrect password attempts", "user NOT in sudoers"
		a.Action = ActFailure
		return p.event(a, "warning", fmt.Sprintf("sudo denegado a %s (%s): %s", m[1], reason, m[4]))
	}
	return p.event(a, "info", fmt.Sprintf("%s ejecutó como %s: %s", m[1], m[3], m[4]))
}

func (p *accessParser) pamService(ident, pid, msg string) *LogEntry {
	name := map[string]string{"xrdp-sesman": "RDP", "login": "Consola", "su": "su", "cockpit-session": "Cockpit"}[ident]
	if m := rePamFail.FindStringSubmatch(msg); m != nil {
		a := Access{Service: name, Action: ActFailure, User: m[2], IP: m[1]}
		return p.event(a, "warning", fmt.Sprintf("Fallo de autenticación en %s: %s %s", name, a.User, a.IP))
	}
	if m := rePamOpen.FindStringSubmatch(msg); m != nil {
		if ident == "su" {
			a := Access{Service: name, Action: ActPrivilege, User: m[2]}
			return p.event(a, "info", fmt.Sprintf("%s cambió a %s con su", m[2], m[1]))
		}
		a := Access{Service: name, Action: ActLogin, User: m[1]}
		return p.event(a, "info", fmt.Sprintf("Acceso por %s de %s", name, a.User))
	}
	if m := rePamClose.FindStringSubmatch(msg); m != nil && ident != "su" {
		a := Access{Service: name, Action: ActLogout, User: m[1]}
		return p.event(a, "info", fmt.Sprintf("Fin de sesión de %s en %s", a.User, name))
	}
	return nil
}
