package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func isAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

// protectDir deja el directorio accesible solo a SYSTEM y Administradores.
func protectDir(dir string) error {
	out, err := exec.Command("icacls", dir, "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls: %w: %s", err, out)
	}
	return nil
}

// --- Registro de eventos (wevtapi) ---

var (
	wevtapi         = windows.NewLazySystemDLL("wevtapi.dll")
	pEvtSubscribe   = wevtapi.NewProc("EvtSubscribe")
	pEvtQuery       = wevtapi.NewProc("EvtQuery")
	pEvtNext        = wevtapi.NewProc("EvtNext")
	pEvtRender      = wevtapi.NewProc("EvtRender")
	pEvtClose       = wevtapi.NewProc("EvtClose")
	pEvtOpenPubMeta = wevtapi.NewProc("EvtOpenPublisherMetadata")
	pEvtFormatMsg   = wevtapi.NewProc("EvtFormatMessage")
)

const (
	evtQueryChannelPath      = 0x1
	evtQueryReverseDirection = 0x200
	evtSubscribeToFuture     = 1
	evtRenderEventXML        = 1
	evtFormatMessageEvent    = 1
)

func evtClose(h uintptr) { pEvtClose.Call(h) }

// evtNext devuelve hasta 32 eventos; vacío cuando no quedan más.
func evtNext(set uintptr) []uintptr {
	var hs [32]uintptr
	var n uint32
	ok, _, _ := pEvtNext.Call(set, uintptr(len(hs)), uintptr(unsafe.Pointer(&hs[0])), 0, 0, uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return nil
	}
	return hs[:n]
}

func evtXML(h uintptr) (string, error) {
	buf := make([]uint16, 8192)
	for range 2 {
		var used, props uint32
		ok, _, err := pEvtRender.Call(0, h, evtRenderEventXML, uintptr(len(buf)*2),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
		if ok != 0 {
			return windows.UTF16ToString(buf), nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return "", err
		}
		buf = make([]uint16, used/2+1)
	}
	return "", windows.ERROR_INSUFFICIENT_BUFFER
}

// evtMessage obtiene el texto legible del evento, o "" si no está disponible.
func evtMessage(h uintptr, provider string) string {
	name, err := windows.UTF16PtrFromString(provider)
	if err != nil {
		return ""
	}
	meta, _, _ := pEvtOpenPubMeta.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0)
	if meta == 0 {
		return ""
	}
	defer evtClose(meta)
	buf := make([]uint16, 4096)
	for range 2 {
		var used uint32
		ok, _, err := pEvtFormatMsg.Call(meta, h, 0, 0, 0, evtFormatMessageEvent, uintptr(len(buf)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)))
		if ok != 0 {
			return windows.UTF16ToString(buf)
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return ""
		}
		buf = make([]uint16, used+1)
	}
	return ""
}

func queryXML(channel string, selects ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<QueryList><Query Id="0" Path="%s">`, channel)
	for _, s := range selects {
		fmt.Fprintf(&b, `<Select Path="%s">%s</Select>`, channel, s)
	}
	b.WriteString(`</Query></QueryList>`)
	return b.String()
}

// followChannel carga el historial de forma síncrona y sigue los eventos nuevos.
func followChannel(ctx context.Context, query string, backlog int, fn func(h uintptr, e *winEvent, live bool)) error {
	q, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return err
	}
	signal, err := windows.CreateEvent(nil, 1, 1, nil) // reinicio manual
	if err != nil {
		return err
	}
	// Se suscribe antes de leer el historial para no perder nada en medio;
	// los repetidos se descartan por número de registro.
	sub, _, err := pEvtSubscribe.Call(0, uintptr(signal), 0, uintptr(unsafe.Pointer(q)), 0, 0, 0, evtSubscribeToFuture)
	if sub == 0 {
		windows.CloseHandle(signal)
		return err
	}
	handle := func(h uintptr) *winEvent {
		if x, err := evtXML(h); err == nil {
			if e, err := parseWinEvent(x); err == nil {
				return e
			}
		}
		return nil
	}

	var last uint64
	if set, _, _ := pEvtQuery.Call(0, 0, uintptr(unsafe.Pointer(q)), evtQueryChannelPath|evtQueryReverseDirection); set != 0 {
		var hs []uintptr
		for len(hs) < backlog {
			batch := evtNext(set)
			if len(batch) == 0 {
				break
			}
			hs = append(hs, batch...)
		}
		for i := len(hs) - 1; i >= 0; i-- { // del más antiguo al más reciente
			if e := handle(hs[i]); e != nil {
				last = max(last, e.System.EventRecordID)
				fn(hs[i], e, false)
			}
			evtClose(hs[i])
		}
		evtClose(set)
	}

	go func() {
		defer windows.CloseHandle(signal)
		defer evtClose(sub)
		for ctx.Err() == nil {
			windows.WaitForSingleObject(signal, 1000)
			windows.ResetEvent(signal)
			for {
				batch := evtNext(sub)
				if len(batch) == 0 {
					break
				}
				for _, h := range batch {
					if e := handle(h); e != nil && e.System.EventRecordID > last {
						fn(h, e, true)
					}
					evtClose(h)
				}
			}
		}
	}()
	return nil
}

func startLogs(ctx context.Context, e *Engine, backlog int) {
	sec := &winSecurityParser{}
	err := followChannel(ctx, queryXML("Security",
		"*[System[(EventID=4625 or EventID=4778 or EventID=4779 or EventID=4740 or EventID=4720 or EventID=4726 or EventID=4732 or EventID=1102)]]",
		"*[System[(EventID=4624)] and EventData[Data[@Name='LogonType']='2' or Data[@Name='LogonType']='7' or Data[@Name='LogonType']='8' or Data[@Name='LogonType']='10']]",
		"*[System[(EventID=4634)] and EventData[Data[@Name='LogonType']='2' or Data[@Name='LogonType']='10']]",
	), backlog, func(_ uintptr, ev *winEvent, live bool) {
		if l := sec.parse(ev); l != nil {
			e.addLog(*l, live)
		}
	})
	if err != nil {
		e.warn("No se puede leer el registro de seguridad de Windows (ejecuta como Administrador): " + err.Error())
	}

	ssh := newAccessParser(false)
	// Si OpenSSH Server no está instalado el canal no existe; no es un error.
	followChannel(ctx, queryXML("OpenSSH/Operational", "*"), backlog, func(_ uintptr, ev *winEvent, live bool) {
		if l := ssh.parse("sshd", "", ev.get("payload")); l != nil {
			l.Time = ev.time()
			e.addLog(*l, live)
		}
	})

	levels := map[int]string{1: "critical", 2: "error", 3: "warning"}
	for _, ch := range []string{"System", "Application"} {
		err := followChannel(ctx, queryXML(ch, "*[System[(Level=1 or Level=2 or Level=3)]]"), 300, func(h uintptr, ev *winEvent, live bool) {
			msg := evtMessage(h, ev.System.Provider.Name)
			if msg == "" {
				var parts []string
				for _, d := range ev.EventData.Data {
					parts = append(parts, d.Value)
				}
				msg = fmt.Sprintf("Evento %d: %s", ev.System.EventID, strings.Join(parts, " "))
			}
			e.addLog(LogEntry{Time: ev.time(), Kind: KindSystem, Level: levels[ev.System.Level], Source: ev.System.Provider.Name, Message: msg}, live)
		})
		if err != nil {
			e.warn("No se puede leer el registro " + ch + ": " + err.Error())
		}
	}
}

// --- Sesiones (Terminal Services) ---

var pWTSQuery = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

func wtsString(session uint32, class uintptr) string {
	var p *uint16
	var n uint32
	ok, _, _ := pWTSQuery.Call(0, uintptr(session), class, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n)))
	if ok == 0 || p == nil {
		return ""
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(p)))
	return windows.UTF16PtrToString(p)
}

func readSessions() []Session {
	out := []Session{}
	var p *windows.WTS_SESSION_INFO
	var n uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &p, &n) != nil {
		return out
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(p)))
	for _, s := range unsafe.Slice(p, n) {
		user := wtsString(s.SessionID, 5) // WTSUserName
		if user == "" {
			continue
		}
		state := "desconectada"
		if s.State == windows.WTSActive {
			state = "activa"
		}
		out = append(out, Session{User: clean(user), From: clean(wtsString(s.SessionID, 10)), // WTSClientName
			TTY: clean(windows.UTF16PtrToString(s.WindowStationName)), State: state})
	}
	return out
}

// --- Servicios ---

func openService(m *mgr.Mgr, name string, access uint32) (*mgr.Service, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenService(m.Handle, n, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: h}, nil
}

func serviceStatus(name string) ServiceStatus {
	r := ServiceStatus{Name: name, State: "desconocido"}
	h, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return r
	}
	m := &mgr.Mgr{Handle: h}
	defer m.Disconnect()
	s, err := openService(m, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			r.State = "no instalado"
		}
		return r
	}
	defer s.Close()
	if st, err := s.Query(); err == nil {
		r.Up = st.State == svc.Running
		r.State = map[svc.State]string{svc.Running: "en ejecución", svc.Stopped: "detenido", svc.Paused: "en pausa",
			svc.StartPending: "iniciando", svc.StopPending: "deteniéndose"}[st.State]
	}
	return r
}

func adbHint() string {
	return "Descarga platform-tools de https://developer.android.com/tools/releases/platform-tools y descomprímelo en " + installDir()
}

func setupPhone(cfg PhoneConfig) error {
	if _, err := os.Stat(filepath.Join(installDir(), "platform-tools", "adb.exe")); err == nil {
		return nil
	}
	if _, err := findADB(cfg); err != nil {
		return fmt.Errorf("%w. %s", err, adbHint())
	}
	return nil
}

const serviceName = "srvmon"

func installDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "srvmon") }

func stopService(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return err
	}
	for range 50 {
		time.Sleep(200 * time.Millisecond)
		if st, err = s.Query(); err != nil || st.State == svc.Stopped {
			return err
		}
	}
	return errors.New("el servicio no se detuvo a tiempo")
}

func installService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	exe := filepath.Join(installDir(), "srvmon.exe")
	s, err := m.OpenService(serviceName)
	exists := err == nil
	if exists { // actualización: hay que detenerlo para reemplazar el .exe
		if err := stopService(s); err != nil {
			s.Close()
			return err
		}
	}
	if err := copySelf(exe); err != nil {
		return err
	}
	if !exists {
		s, err = m.CreateService(serviceName, exe, mgr.Config{DisplayName: "srvmon - monitor de servidor",
			Description: "Métricas, accesos remotos y alertas.", StartType: mgr.StartAutomatic},
			"serve", "--config", systemConfigPath())
		if err != nil {
			return err
		}
		s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 86400)
		s.SetRecoveryActionsOnNonCrashFailures(true)
	}
	defer s.Close()
	return s.Start()
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := stopService(s); err != nil {
		return err
	}
	if err := s.Delete(); err != nil {
		return err
	}
	os.Remove(filepath.Join(installDir(), "srvmon.exe")) // falla si se ejecuta desde ahí; inofensivo
	return nil
}

func serviceLogHint() string { return filepath.Join(systemDir(), "srvmon.log") }

func restartHint() string { return "Restart-Service srvmon" }

type winService struct{ run func(context.Context) error }

func (w winService) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.run(ctx) }()
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			log.Printf("el servicio terminó: %v", err)
			return true, 1
		case r := <-req:
			switch r.Cmd {
			case svc.Interrogate:
				st <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
				}
				return false, 0
			}
		}
	}
}

func runAsService(run func(context.Context) error) (bool, error) {
	is, err := svc.IsWindowsService()
	if err != nil || !is {
		return false, err
	}
	path := filepath.Join(systemDir(), "srvmon.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 5<<20 {
		os.Rename(path, path+".old")
	}
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
	return true, svc.Run(serviceName, winService{run})
}
