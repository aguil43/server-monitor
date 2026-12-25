package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSSHParser(t *testing.T) {
	p := newAccessParser(true)
	cases := []struct{ pid, msg, action, user, ip string }{
		{"1", "Accepted password for ana from 10.0.0.5 port 5533 ssh2", ActLogin, "ana", "10.0.0.5"},
		{"1", "pam_unix(sshd:session): session opened for user ana(uid=1000) by ana(uid=0)", "", "", ""},
		{"1", "pam_unix(sshd:session): session closed for user ana", ActLogout, "ana", "10.0.0.5"},
		{"2", "Failed password for root from 2001:db8::1 port 22 ssh2", ActFailure, "root", "2001:db8::1"},
		{"2", "Connection closed by authenticating user root 2001:db8::1 port 22 [preauth]", "", "", ""}, // ya contado
		{"3", "Connection closed by invalid user admin 9.9.9.9 port 41 [preauth]", ActFailure, "admin", "9.9.9.9"},
		// Nombre de usuario malicioso que intenta suplantar la IP.
		{"4", "Failed password for invalid user x from 1.1.1.1 port 1 from 6.6.6.6 port 77 ssh2", ActFailure, "x from 1.1.1.1 port 1", "6.6.6.6"},
		{"5", "Server listening on 0.0.0.0 port 22.", "", "", ""},
	}
	for _, c := range cases {
		l := p.parse("sshd", c.pid, c.msg)
		if c.action == "" {
			if l != nil {
				t.Errorf("%q: se esperaba nil, hay %+v", c.msg, l.Access)
			}
			continue
		}
		if l == nil || l.Access.Action != c.action || l.Access.User != c.user || l.Access.IP != c.ip {
			t.Errorf("%q: %+v", c.msg, l)
		}
	}
}

func TestSudoParser(t *testing.T) {
	p := newAccessParser(true)
	ok := p.parse("sudo", "", "     ana : TTY=pts/0 ; PWD=/home/ana ; USER=root ; COMMAND=/usr/bin/apt update")
	if ok == nil || ok.Access.Action != ActPrivilege || ok.Access.User != "ana" || !strings.HasSuffix(ok.Message, "/usr/bin/apt update") {
		t.Fatalf("%+v", ok)
	}
	bad := p.parse("sudo", "", "ana : 3 incorrect password attempts ; TTY=pts/0 ; PWD=/ ; USER=root ; COMMAND=/bin/sh")
	if bad == nil || bad.Access.Action != ActFailure {
		t.Fatalf("%+v", bad)
	}
	if bad := p.parse("sudo", "", "eve : user NOT in sudoers ; TTY=pts/0 ; PWD=/ ; USER=root ; COMMAND=/bin/sh"); bad == nil || bad.Access.Action != ActFailure {
		t.Fatalf("%+v", bad)
	}
}

func winXML(id int, ts string, data ...string) string {
	s := `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Security-Auditing' Guid='{x}'/><EventID>` +
		strings.TrimSpace(string(rune('0'+id/1000))+string(rune('0'+id/100%10))+string(rune('0'+id/10%10))+string(rune('0'+id%10))) +
		`</EventID><Level>0</Level><TimeCreated SystemTime='` + ts + `'/><EventRecordID>42</EventRecordID></System><EventData>`
	for i := 0; i < len(data); i += 2 {
		s += `<Data Name='` + data[i] + `'>` + data[i+1] + `</Data>`
	}
	return s + `</EventData></Event>`
}

func TestWindowsEvents(t *testing.T) {
	p := &winSecurityParser{}
	parse := func(x string) *LogEntry {
		e, err := parseWinEvent(x)
		if err != nil {
			t.Fatal(err)
		}
		if e.System.EventRecordID != 42 {
			t.Fatal("EventRecordID no leído")
		}
		return p.parse(e)
	}
	ts := "2026-12-24T10:00:00.1234567Z"
	rdp := winXML(4624, ts, "TargetUserSid", "S-1-5-21-1", "TargetUserName", "Admin", "TargetDomainName", "SRV", "LogonType", "10", "IpAddress", "10.0.0.9")
	l := parse(rdp)
	if l == nil || l.Access.Service != "RDP" || l.Access.User != `SRV\Admin` || l.Access.IP != "10.0.0.9" || l.Time != 1798106400123 {
		t.Fatalf("%+v", l)
	}
	if parse(rdp) != nil {
		t.Error("el segundo token del mismo acceso debe ignorarse")
	}
	if parse(winXML(4624, ts, "TargetUserSid", "S-1-5-90-0-1", "TargetUserName", "DWM-1", "LogonType", "2")) != nil {
		t.Error("DWM no es un acceso")
	}
	f := winXML(4625, ts, "TargetUserName", "root", "TargetDomainName", "-", "LogonType", "3", "SubStatus", "0xC0000064", "IpAddress", "6.6.6.6")
	for range 2 { // los fallos no se deduplican: cuentan para fuerza bruta
		if l := parse(f); l == nil || l.Access.Action != ActFailure || l.Access.User != "root" || l.Access.Method != "usuario inexistente" {
			t.Fatalf("%+v", l)
		}
	}
	if l := parse(winXML(1102, ts)); l == nil || l.Level != "critical" {
		t.Fatalf("%+v", l)
	}
	// OpenSSH en Windows no tiene PAM: el cierre es "Disconnected from user".
	if l := newAccessParser(false).parse("sshd", "", "Disconnected from user ana 10.0.0.5 port 5533"); l == nil || l.Access.Action != ActLogout {
		t.Fatalf("%+v", l)
	}
}

func TestSyslog(t *testing.T) {
	for _, s := range []string{"2026-12-24T19:59:33.550248+00:00 host sshd[65]: hola: x", "Dec  4 19:59:33 host sshd[65]: hola: x"} {
		if _, id, pid, msg, ok := parseSyslog(s); !ok || id != "sshd" || pid != "65" || msg != "hola: x" {
			t.Errorf("%q: %v %q %q %q", s, ok, id, pid, msg)
		}
	}
}

func access(action, ip string) LogEntry {
	return LogEntry{Kind: KindAccess, Level: "info", Access: &Access{Service: "SSH", Action: action, User: "u", IP: ip}}
}

func TestAlerts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "alerts.jsonl")
	cfg := defaultConfig()
	cfg.Alerts.SustainedSec = 0
	var got []Alert
	m := newAlertManager(cfg, file, func(a Alert) { got = append(got, a) })
	for range 7 {
		m.checkAccess(access(ActFailure, "6.6.6.6"))
	}
	if len(got) != 1 || got[0].Key != "brute:6.6.6.6" {
		t.Fatalf("debe haber una sola alerta de fuerza bruta: %+v", got)
	}
	m.checkAccess(access(ActLogin, "6.6.6.6"))
	if got[1].Level != "critical" {
		t.Fatalf("%+v", got[1])
	}
	m.checkAccess(access(ActLogin, "10.0.0.1"))
	if got[2].Level != "info" {
		t.Fatalf("%+v", got[2])
	}
	m.checkMetrics(Metrics{CPU: 99, Disks: []DiskInfo{{Mount: "/", Pct: 91}}}, nil)
	m.checkMetrics(Metrics{CPU: 99, Disks: []DiskInfo{{Mount: "/", Pct: 96}}}, nil) // empeora
	m.checkMetrics(Metrics{CPU: 5, Disks: []DiskInfo{{Mount: "/", Pct: 50}}}, nil)
	var states []string
	for _, a := range got[3:] {
		states = append(states, a.Key+":"+a.Level+":"+a.State)
	}
	want := "cpu:warning:active disk:/:warning:active disk:/:critical:active cpu:warning:resolved disk:/:critical:resolved"
	if s := strings.Join(states, " "); s != want {
		t.Fatalf("\n%s\n%s", s, want)
	}
	// Tras reiniciar se conserva el historial y no quedan alertas huérfanas.
	again := newAlertManager(cfg, file, func(Alert) {}).list()
	if len(again) != 5 {
		t.Fatalf("%d alertas", len(again))
	}
	for _, a := range again {
		if a.State == "active" {
			t.Errorf("huérfana: %+v", a)
		}
	}
}

func TestSustainedCondition(t *testing.T) {
	m := newAlertManager(defaultConfig(), "", func(Alert) {}) // 60 s
	m.checkMetrics(Metrics{CPU: 99}, nil)
	if len(m.list()) != 0 {
		t.Fatal("un pico puntual no debe alertar")
	}
	m.since["cpu"] = time.Now().Add(-61 * time.Second)
	m.checkMetrics(Metrics{CPU: 99}, nil)
	if len(m.list()) != 1 {
		t.Fatal("una carga sostenida debe alertar")
	}
}

func testEngine() *Engine {
	e := &Engine{cfg: defaultConfig(), logs: map[string][]LogEntry{}, subs: map[chan Event]struct{}{}}
	e.alerts = newAlertManager(e.cfg, "", func(a Alert) { e.publish(Event{Alert: &a}) })
	return e
}

func TestServerAuthAndRemote(t *testing.T) {
	t.Parallel()
	h, _ := hashPassword("correcta-123")
	cfg := defaultConfig()
	cfg.PasswordHash = h
	e := testEngine()
	ts := httptest.NewServer(newServer(cfg, e).handler())
	defer ts.Close()

	for _, p := range []string{"snapshot", "history", "logs", "alerts", "stream"} {
		r, err := http.Get(ts.URL + "/api/" + p)
		if err != nil || r.StatusCode != 401 {
			t.Errorf("/api/%s sin sesión: %v %v", p, r.StatusCode, err)
		}
	}
	c, err := newRemote(ts.URL, "correcta-123")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := c.Subscribe(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.RLock()
		n := len(e.subs)
		e.mu.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("el flujo no se abrió")
		}
		time.Sleep(5 * time.Millisecond)
	}
	l := access(ActFailure, "6.6.6.6")
	l.Message = "malo\x1b[31m\nsegunda"
	e.addLog(l, true)
	select {
	case ev := <-ch:
		if ev.Log == nil || ev.Log.Message != "malo[31m segunda" || ev.Log.Access.IP != "6.6.6.6" {
			t.Fatalf("%+v", ev.Log)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sin evento en tiempo real")
	}
	if ls, err := c.Logs(KindAccess, 10); err != nil || len(ls) != 1 {
		t.Fatalf("%v %v", ls, err)
	}

	for i := range maxFails + 1 {
		_, err := newRemote(ts.URL, "mala")
		if err == nil || i == maxFails && !strings.Contains(err.Error(), "Demasiados") {
			t.Fatalf("intento %d: %v", i, err)
		}
	}
}

func TestFollowFileRotation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.log")
	os.WriteFile(path, []byte("vieja\n"), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan string, 10)
	go followFile(ctx, path, 1000, func(s string, live bool) {
		if live {
			s += "*"
		}
		ch <- s
	})
	next := func(want string) {
		t.Helper()
		select {
		case s := <-ch:
			if s != want {
				t.Fatalf("%q, se esperaba %q", s, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no llegó %q", want)
		}
	}
	next("vieja")
	os.Rename(path, path+".1")
	os.WriteFile(path, []byte("nueva\n"), 0o600)
	next("nueva*")
}

func TestProcName(t *testing.T) {
	for in, want := range map[string]string{"chrome --type=x --token=secreto": "chrome", "next-server (v16)": "next-server (v16)", "a-b": "a-b"} {
		if got := procName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestPassword(t *testing.T) {
	t.Parallel()
	h, err := hashPassword("secreta")
	if err != nil || !checkPassword(h, "secreta") || checkPassword(h, "otra") || checkPassword("", "") {
		t.Fatal("verificación de contraseña incorrecta")
	}
}

func TestParseDevices(t *testing.T) {
	out := "* daemon started successfully\nList of devices attached\n" +
		"0123abc                device usb:1-3 product:x model:GT_I9195 device:serranolte transport_id:7\n" +
		"4df1                   unauthorized usb:1-4\n" +
		"????????????           no permissions (missing udev rules? user is in the plugdev group); see [http://x] usb:1-2\n"
	ds := parseDevices(out)
	if len(ds) != 3 || ds[0] != (adbDevice{"0123abc", "device", "GT I9195", "7"}) || ds[1].state != "unauthorized" || ds[2].state != "no permissions" {
		t.Fatalf("%+v", ds)
	}
	any, one := PhoneConfig{}, PhoneConfig{Serials: []string{"emulator-1"}}
	if !any.wanted("0123abc") || any.wanted("emulator-1") || any.wanted("10.0.0.2:5555") || !one.wanted("emulator-1") || one.wanted("0123abc") {
		t.Fatal("filtro de teléfonos")
	}
}

func TestServePanel(t *testing.T) {
	for _, c := range []struct {
		name, last string
		bye        bool
	}{{"cierre voluntario", "bye\n", true}, {"cable desconectado", "", false}} {
		t.Run(c.name, func(t *testing.T) {
			a, b := net.Pipe()
			go func() {
				r := bufio.NewReader(b)
				b.Write([]byte("srvmon 1\n"))
				for range 2 {
					l, _ := r.ReadString('\n')
					var f panelData
					if json.Unmarshal([]byte(l), &f) != nil || len(f.Servers) != 1 || f.Servers[0].Host != "h" {
						t.Errorf("trama: %q", l)
					}
					b.Write([]byte("ok\n"))
				}
				r.ReadString('\n')
				b.Write([]byte(c.last))
				b.Close()
			}()
			ready := false
			greeted, bye, _ := servePanel(context.Background(), a, time.Millisecond, func() panelData { return panelData{Servers: []panelFrame{{Host: "h"}}} }, func() { ready = true })
			if !greeted || !ready || bye != c.bye {
				t.Fatal(greeted, ready, bye)
			}
		})
	}
	a, b := net.Pipe()
	b.Close() // adb acepta aunque la app no escuche
	if greeted, _, err := servePanel(context.Background(), a, time.Second, nil, nil); greeted || err == nil {
		t.Fatal("sin saludo no hay sesión")
	}
}

func TestMirror(t *testing.T) {
	t.Parallel()
	h, _ := hashPassword("correcta-123")
	cfg := defaultConfig()
	cfg.PasswordHash = h
	far := testEngine()
	far.host.Name = "lejano"
	old := access(ActLogin, "10.0.0.1")
	old.Message = "antiguo"
	far.addLog(old, false)
	ts := httptest.NewServer(newServer(cfg, far).handler())
	defer ts.Close()

	near := testEngine()
	near.host.Name = "local"
	near.cfg.Servers = []ServerConfig{{"dos", ts.URL, "correcta-123"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchServers(ctx, near)
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("no ocurrió: ", what)
			}
		}
	}
	m := near.mirrors[0]
	until("conexión", m.isOnline)
	far.mu.Lock()
	far.metrics = Metrics{Time: 5, CPU: 42}
	far.mu.Unlock()
	s, _ := far.Snapshot()
	far.publish(Event{Snapshot: &s})
	far.addLog(access(ActFailure, "6.6.6.6"), true)
	until("datos en vivo", func() bool {
		d := near.panelFrames()
		return len(d.Servers) == 2 && d.Servers[0].Host == "local" && d.Servers[1].Host == "dos" && d.Servers[1].Online &&
			d.Servers[1].CPU == "42" && len(d.Servers[1].Access) == 2 && d.Servers[1].Access[0].R == "6.6.6.6"
	})
	ts.CloseClientConnections()
	ts.Listener.Close()
	until("desconexión", func() bool { return !m.isOnline() })
	if d := near.panelFrames(); d.Servers[1].Online || d.Servers[1].CPU != "42" {
		t.Fatal("sin conexión debe conservar los últimos datos")
	}
}

func TestServerDownAlert(t *testing.T) {
	m := newAlertManager(defaultConfig(), "", func(Alert) {})
	m.checkServer("dos", false)
	if len(m.list()) != 0 {
		t.Fatal("un corte breve no debe alertar")
	}
	m.since["server:dos"] = time.Now().Add(-2 * time.Minute)
	m.checkServer("dos", false)
	m.checkServer("dos", true)
	if l := m.list(); len(l) != 1 || l[0].Level != "critical" || l[0].State != "resolved" {
		t.Fatalf("%+v", l)
	}
}
