package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/host"
)

func isAdmin() bool               { return os.Geteuid() == 0 }
func protectDir(dir string) error { return os.Chmod(dir, 0o700) }

var accessIdents = []string{"sshd", "sshd-session", "sshd-auth", "sudo", "su", "login", "xrdp-sesman",
	"cockpit-session", "useradd", "userdel", "usermod", "groupadd", "groupdel", "gpasswd", "passwd", "chpasswd"}

type journalEntry struct {
	Message  any    `json:"MESSAGE"`
	Priority string `json:"PRIORITY"`
	Ident    string `json:"SYSLOG_IDENTIFIER"`
	Comm     string `json:"_COMM"`
	Exe      string `json:"_EXE"`
	UID      string `json:"_UID"`
	PID      string `json:"_PID"`
	Time     string `json:"__REALTIME_TIMESTAMP"`
	Cursor   string `json:"__CURSOR"`
}

func (j *journalEntry) text() string {
	switch v := j.Message.(type) {
	case string:
		return v
	case []any: // journald envía bytes cuando hay caracteres no imprimibles
		b := make([]byte, 0, len(v))
		for _, x := range v {
			if n, ok := x.(float64); ok {
				b = append(b, byte(n))
			}
		}
		return string(b)
	}
	return ""
}

// trusted descarta mensajes falsificados: cualquier usuario local puede ejecutar
// `logger -t sshd ...`, pero no puede alterar _UID ni _EXE.
func (j *journalEntry) trusted() bool {
	return j.UID == "0" || strings.HasPrefix(j.Exe, "/usr/bin/") && filepath.Base(j.Exe) == j.Ident
}

var priorities = map[string]string{"0": "critical", "1": "critical", "2": "critical", "3": "error", "4": "warning"}

func startLogs(ctx context.Context, e *Engine, backlog int) {
	if _, err := exec.LookPath("journalctl"); err != nil {
		startAuthLogFile(ctx, e)
		return
	}
	for _, g := range []string{"/var/log/journal/*/system.journal", "/run/log/journal/*/system.journal"} {
		files, _ := filepath.Glob(g)
		for _, p := range files {
			if f, err := os.Open(p); errors.Is(err, os.ErrPermission) {
				e.warn("Sin permiso para leer el journal del sistema: usa sudo o añade tu usuario al grupo systemd-journal.")
			} else if err == nil {
				f.Close()
			}
		}
	}
	parser := newAccessParser(true)
	isAccess := map[string]bool{}
	var accessArgs []string
	for _, i := range accessIdents {
		isAccess[i] = true
		accessArgs = append(accessArgs, "SYSLOG_IDENTIFIER="+i)
	}
	stamp := func(j *journalEntry) int64 {
		us, _ := strconv.ParseInt(j.Time, 10, 64)
		return us / 1000
	}
	followJournal(ctx, e, backlog, accessArgs, func(j *journalEntry, live bool) {
		if !j.trusted() {
			return
		}
		if l := parser.parse(j.Ident, j.PID, j.text()); l != nil {
			l.Time = stamp(j)
			e.addLog(*l, live)
		}
	})
	followJournal(ctx, e, 1000, []string{"PRIORITY=0", "PRIORITY=1", "PRIORITY=2", "PRIORITY=3", "PRIORITY=4"}, func(j *journalEntry, live bool) {
		src := j.Ident
		if src == "" {
			src = j.Comm
		}
		if isAccess[src] {
			// Los accesos ya salen en su sección; aquí solo errores del propio servicio.
			if j.Priority == "4" || strings.HasPrefix(j.text(), "pam_") {
				return
			}
		}
		e.addLog(LogEntry{Time: stamp(j), Kind: KindSystem, Level: priorities[j.Priority], Source: src, Message: j.text()}, live)
	})
}

// followJournal carga el historial de forma síncrona y luego sigue desde el último cursor.
func followJournal(ctx context.Context, e *Engine, backlog int, match []string, fn func(*journalEntry, bool)) {
	cursor := ""
	run := func(live bool, args ...string) error {
		args = append(args, "-o", "json", "--no-pager", "-q",
			"--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_COMM,_EXE,_UID,_PID")
		cmd := exec.CommandContext(ctx, "journalctl", append(args, match...)...)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var j journalEntry
			if json.Unmarshal(sc.Bytes(), &j) == nil {
				cursor = j.Cursor
				fn(&j, live)
			}
		}
		if sc.Err() != nil { // línea gigantesca: reiniciar en vez de bloquear
			cmd.Process.Kill()
		}
		return cmd.Wait()
	}
	started := time.Now()
	if err := run(false, "-n", strconv.Itoa(backlog)); err != nil && ctx.Err() == nil {
		e.warn("No se pudo leer el journal: " + err.Error())
	}
	go func() {
		for ctx.Err() == nil {
			if cursor != "" {
				run(true, "-f", "--no-tail", "--after-cursor="+cursor)
			} else {
				run(true, "-f", "--no-tail", fmt.Sprintf("--since=@%d", started.Unix()))
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}()
}

// startAuthLogFile es la alternativa para sistemas sin systemd.
func startAuthLogFile(ctx context.Context, e *Engine) {
	for _, path := range []string{"/var/log/auth.log", "/var/log/secure"} {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		parser := newAccessParser(true)
		go func() {
			err := followFile(ctx, path, 4<<20, func(s string, live bool) {
				if t, ident, pid, msg, ok := parseSyslog(s); ok {
					if l := parser.parse(ident, pid, msg); l != nil {
						l.Time = t
						e.addLog(*l, live)
					}
				}
			})
			if err != nil {
				e.warn("No se puede leer " + path + ": " + err.Error())
			}
		}()
		time.Sleep(300 * time.Millisecond) // deja entrar el historial
		return
	}
	e.warn("No se encontró journalctl ni /var/log/auth.log: no hay registro de accesos.")
}

func readSessions() []Session {
	us, _ := host.Users()
	out := []Session{}
	for _, u := range us {
		out = append(out, Session{User: clean(u.User), From: clean(u.Host), TTY: clean(u.Terminal), Since: int64(u.Started) * 1000})
	}
	return out
}

func serviceStatus(name string) ServiceStatus {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", "--", name).Output()
	st := strings.TrimSpace(string(out))
	up := st == "active"
	names := map[string]string{"": "desconocido", "active": "activo", "inactive": "inactivo", "failed": "fallido",
		"activating": "iniciando", "deactivating": "deteniéndose"}
	if n, ok := names[st]; ok {
		st = n
	}
	return ServiceStatus{Name: name, Up: up, State: st}
}

const unitPath = "/etc/systemd/system/srvmon.service"

const unitFile = `[Unit]
Description=srvmon - monitor de servidor
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/srvmon serve --config %d/config.json
LoadCredential=config.json:/etc/srvmon/config.json
DynamicUser=yes
SupplementaryGroups=systemd-journal adm
StateDirectory=srvmon
StateDirectoryMode=0700
Restart=on-failure
RestartSec=5
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectHome=read-only
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
PrivateDevices=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes

[Install]
WantedBy=multi-user.target
`

const (
	phoneDropIn = "/etc/systemd/system/srvmon.service.d/phone.conf"
	phoneRules  = "/etc/udev/rules.d/70-srvmon-phone.rules"
)

// El servicio solo gana acceso a dispositivos USB, y solo si se activa el panel.
const phoneDropInText = `[Service]
PrivateDevices=no
DevicePolicy=closed
DeviceAllow=char-usb_device rw
SupplementaryGroups=plugdev
`

// ff4201 es la interfaz de depuración de Android (adb), sea cual sea el fabricante.
const phoneRulesText = `ACTION!="remove", SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ENV{ID_USB_INTERFACES}=="*:ff4201:*", MODE="0660", GROUP="plugdev"
`

func adbHint() string { return "Instálalo con: sudo apt install adb" }

func setupPhone(cfg PhoneConfig) error {
	if _, err := findADB(cfg); err != nil {
		if _, err := exec.LookPath("apt-get"); err != nil {
			return errors.New("instala adb (android platform-tools) y repite")
		}
		fmt.Println("Instalando adb…")
		cmd := exec.Command("apt-get", "install", "-y", "adb")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("no se pudo instalar adb: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(phoneDropIn), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(phoneDropIn, []byte(phoneDropInText), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(phoneRules, []byte(phoneRulesText), 0o644); err != nil {
		return err
	}
	if err := command("udevadm", "control", "--reload"); err != nil {
		return err
	}
	if err := command("udevadm", "trigger", "--subsystem-match=usb", "--action=change"); err != nil {
		return err
	}
	// Un servidor adb ya abierto usaría la clave de otro usuario y, al reiniciar
	// el equipo, el teléfono volvería a pedir autorización. El servicio abre el suyo.
	if path, err := findADB(cfg); err == nil {
		command(path, "kill-server")
	}
	return nil
}

func command(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func installService() error {
	if err := copySelf("/usr/local/bin/srvmon"); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath, []byte(unitFile), 0o644); err != nil {
		return err
	}
	if err := command("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := command("systemctl", "enable", "srvmon"); err != nil {
		return err
	}
	return command("systemctl", "restart", "srvmon")
}

func uninstallService() error {
	if err := command("systemctl", "disable", "--now", "srvmon"); err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil {
		return err
	}
	os.Remove(phoneDropIn)
	os.Remove(filepath.Dir(phoneDropIn))
	os.Remove(phoneRules)
	os.Remove("/usr/local/bin/srvmon")
	return command("systemctl", "daemon-reload")
}

func serviceLogHint() string { return "journalctl -u srvmon -n 5" }

func restartHint() string { return "sudo systemctl restart srvmon" }

// runAsService solo aplica a Windows; en Linux systemd gestiona el proceso.
func runAsService(func(context.Context) error) (bool, error) { return false, nil }
