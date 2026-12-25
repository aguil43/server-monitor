package main

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"
)

// Interpretación de eventos de Windows. No depende de la API de Windows, así
// que se puede probar en cualquier sistema.

type winEvent struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		}
		EventID     int
		Level       int
		TimeCreated struct {
			SystemTime string `xml:"SystemTime,attr"`
		}
		EventRecordID uint64
	}
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		}
	}
}

func parseWinEvent(s string) (*winEvent, error) {
	e := &winEvent{}
	return e, xml.Unmarshal([]byte(s), e)
}

func (e *winEvent) get(name string) string {
	for _, d := range e.EventData.Data {
		if d.Name == name {
			if v := strings.TrimSpace(d.Value); v != "-" {
				return v
			}
			return ""
		}
	}
	return ""
}

func (e *winEvent) time() int64 {
	if t, err := time.Parse(time.RFC3339Nano, e.System.TimeCreated.SystemTime); err == nil {
		return t.UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (e *winEvent) account(prefix string) string {
	u, d := e.get(prefix+"UserName"), e.get(prefix+"DomainName")
	if d != "" && u != "" {
		return d + `\` + u
	}
	return u
}

var winLogonTypes = map[string]string{"2": "Consola", "3": "Red", "7": "Desbloqueo", "8": "Red (texto claro)", "10": "RDP"}

var winFailReasons = map[string]string{
	"0xc0000064": "usuario inexistente", "0xc000006a": "contraseña incorrecta",
	"0xc0000234": "cuenta bloqueada", "0xc0000072": "cuenta deshabilitada",
	"0xc000006f": "fuera de horario", "0xc0000071": "contraseña caducada", "0xc0000193": "cuenta caducada",
}

type winSecurityParser struct{ seen map[string]int64 }

// duplicate: Windows registra dos inicios por cada acceso de un administrador
// (token elevado y filtrado).
func (p *winSecurityParser) duplicate(a Access, t int64) bool {
	if p.seen == nil || len(p.seen) > 5000 {
		p.seen = map[string]int64{}
	}
	k := a.Action + "|" + a.Service + "|" + a.User + "|" + a.IP
	last, ok := p.seen[k]
	p.seen[k] = t
	return ok && t-last < 3000 && t >= last
}

func (p *winSecurityParser) parse(e *winEvent) *LogEntry {
	out := func(a Access, level, msg string) *LogEntry {
		return &LogEntry{Time: e.time(), Kind: KindAccess, Level: level, Source: a.Service, Message: msg, Access: &a}
	}
	lt := e.get("LogonType")
	svc := winLogonTypes[lt]
	if svc == "" {
		svc = "Windows"
	}
	ip := e.get("IpAddress")
	viaSSH := strings.HasSuffix(strings.ToLower(e.get("ProcessName")), `\sshd.exe`) ||
		strings.HasSuffix(strings.ToLower(e.get("ProcessName")), `\sshd-session.exe`)

	switch e.System.EventID {
	case 4624:
		sid := e.get("TargetUserSid")
		// S-1-5-90/96 son cuentas virtuales (DWM, UMFD); SSH llega por su propio canal.
		if viaSSH || strings.HasPrefix(sid, "S-1-5-90-") || strings.HasPrefix(sid, "S-1-5-96-") {
			return nil
		}
		if lt == "7" {
			if ip == "" || ip == "127.0.0.1" || ip == "::1" {
				return nil
			}
			svc = "RDP" // reconexión a una sesión existente
		}
		if lt != "2" && lt != "7" && lt != "8" && lt != "10" {
			return nil
		}
		a := Access{Service: svc, Action: ActLogin, User: e.account("Target"), IP: ip}
		if p.duplicate(a, e.time()) {
			return nil
		}
		return out(a, "info", strings.TrimSuffix(fmt.Sprintf("Acceso por %s de %s desde %s", svc, a.User, ip), " desde "))
	case 4625:
		if viaSSH {
			return nil
		}
		if lt == "3" {
			svc = "RDP/Red" // con NLA los fallos de RDP llegan como tipo 3
		}
		reason := winFailReasons[strings.ToLower(e.get("SubStatus"))]
		if reason == "" {
			reason = winFailReasons[strings.ToLower(e.get("Status"))]
		}
		if reason == "" {
			reason = "credenciales rechazadas"
		}
		a := Access{Service: svc, Action: ActFailure, User: e.account("Target"), IP: ip, Method: reason}
		return out(a, "warning", fmt.Sprintf("Fallo de acceso por %s: %s %s (%s)", svc, a.User, ip, reason))
	case 4634:
		if lt != "10" && lt != "2" {
			return nil
		}
		sid := e.get("TargetUserSid")
		if strings.HasPrefix(sid, "S-1-5-90-") || strings.HasPrefix(sid, "S-1-5-96-") {
			return nil
		}
		a := Access{Service: svc, Action: ActLogout, User: e.account("Target")}
		if p.duplicate(a, e.time()) {
			return nil
		}
		return out(a, "info", fmt.Sprintf("Fin de sesión %s de %s", svc, a.User))
	case 4778, 4779:
		a := Access{Service: "RDP", User: e.get("AccountDomain") + `\` + e.get("AccountName"), IP: e.get("ClientAddress")}
		if a.IP == "LOCAL" || a.IP == "Unknown" {
			a.IP = ""
		}
		if e.System.EventID == 4779 {
			a.Action = ActLogout
			return out(a, "info", fmt.Sprintf("Sesión RDP desconectada: %s %s", a.User, a.IP))
		}
		a.Action = ActLogin
		if p.duplicate(a, e.time()) {
			return nil
		}
		return out(a, "info", fmt.Sprintf("Sesión RDP reconectada: %s %s", a.User, a.IP))
	case 4740:
		a := Access{Service: "Cuentas", Action: ActAccount, User: e.get("TargetUserName")}
		return out(a, "error", "Cuenta bloqueada por intentos fallidos: "+a.User)
	case 4720, 4726, 4732:
		what := map[int]string{4720: "Usuario creado", 4726: "Usuario eliminado", 4732: "Miembro añadido al grupo local"}[e.System.EventID]
		a := Access{Service: "Cuentas", Action: ActAccount, User: e.account("Subject")}
		return out(a, "warning", fmt.Sprintf("%s: %s (por %s)", what, e.get("TargetUserName"), a.User))
	case 1102:
		return out(Access{Service: "Auditoría", Action: ActAccount}, "critical", "El registro de seguridad de Windows fue borrado")
	}
	return nil
}
