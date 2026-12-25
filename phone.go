package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Panel en un teléfono Android conectado por USB. srvmon detecta el teléfono con
// adb, instala y abre la app, y le envía los datos por el cable. Se usa «adb
// forward» (la app escucha) porque «adb reverse» no existe en Android 4.4.

//go:embed panel.apk
var panelAPK []byte

//go:embed android/VERSION
var panelVersionText string

const (
	panelPackage = "com.srvmon.panel"
	panelSocket  = "localabstract:srvmon-panel"
	panelSlots   = 60
)

type PhoneConfig struct {
	Enabled bool     `json:"enabled"`
	Serials []string `json:"serials"` // vacío = cualquier teléfono autorizado
	ADBPath string   `json:"adb_path"`
}

type PhoneStatus struct {
	Serial string `json:"serial"`
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	State  string `json:"state"`
}

type adbDevice struct{ serial, state, model, transport string }

func findADB(cfg PhoneConfig) (string, error) {
	if cfg.ADBPath != "" {
		return cfg.ADBPath, nil
	}
	if runtime.GOOS == "windows" {
		if exe, err := os.Executable(); err == nil {
			p := filepath.Join(filepath.Dir(exe), "platform-tools", "adb.exe")
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	p, err := exec.LookPath("adb")
	if err != nil {
		return "", errors.New("no se encontró adb")
	}
	return p, nil
}

type adb struct{ path string }

func (a adb) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.path, args...)
	// El servidor de adb queda en segundo plano y podría retener la salida abierta.
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	s := strings.TrimSpace(strings.ReplaceAll(string(out), "\r", ""))
	if err != nil {
		return s, fmt.Errorf("adb %s: %w: %s", args[0], err, clean(s))
	}
	return s, nil
}

func (a adb) devices(ctx context.Context) ([]adbDevice, error) {
	out, err := a.run(ctx, 20*time.Second, "devices", "-l")
	return parseDevices(out), err
}

var reDevice = regexp.MustCompile(`^(\S+)\s+(device|unauthorized|offline|authorizing|connecting|recovery|sideload|bootloader|no permissions)\b(.*)$`)

func parseDevices(out string) []adbDevice {
	var ds []adbDevice
	for _, l := range strings.Split(out, "\n") {
		m := reDevice.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		d := adbDevice{serial: m[1], state: m[2]}
		for _, f := range strings.Fields(m[3]) {
			if v, ok := strings.CutPrefix(f, "model:"); ok {
				d.model = strings.ReplaceAll(v, "_", " ")
			} else if v, ok := strings.CutPrefix(f, "transport_id:"); ok {
				d.transport = v
			}
		}
		ds = append(ds, d)
	}
	return ds
}

// wanted ignora emuladores y dispositivos por red salvo que se indiquen.
func (c PhoneConfig) wanted(serial string) bool {
	if len(c.Serials) > 0 {
		return slices.Contains(c.Serials, serial)
	}
	return !strings.HasPrefix(serial, "emulator-") && !strings.Contains(serial, ":")
}

func phoneStateText(state string) string {
	switch state {
	case "unauthorized", "authorizing":
		return "acepta «Permitir depuración USB» en el teléfono y marca «Permitir siempre»"
	case "no permissions":
		return "sin permiso para usar el USB: ejecuta `sudo srvmon install --phone`"
	case "offline", "connecting":
		return "conectando"
	}
	return "modo no compatible: " + state
}

type phoneManager struct {
	cfg    PhoneConfig
	e      *Engine
	adb    adb
	status map[string]PhoneStatus // solo lo toca el bucle de run
}

type phoneUpdate struct {
	serial string
	ok     bool
	state  string
	done   bool
	bye    bool // el usuario cerró la app
}

func runPhones(ctx context.Context, cfg PhoneConfig, e *Engine) {
	path, err := findADB(cfg)
	if err != nil {
		e.warn("Panel del teléfono: " + err.Error() + ". " + adbHint())
		log.Print("panel del teléfono desactivado: ", err)
		return
	}
	m := &phoneManager{cfg: cfg, e: e, adb: adb{path}, status: map[string]PhoneStatus{}}
	if os.Getenv("STATE_DIRECTORY") != "" {
		// adb guarda su clave en HOME; si se perdiera habría que autorizar otra vez.
		os.Setenv("HOME", os.Getenv("STATE_DIRECTORY"))
	}
	m.run(ctx)
}

func (m *phoneManager) run(ctx context.Context) {
	type entry struct {
		cancel    context.CancelFunc
		bye       bool
		retry     time.Time
		transport string
	}
	active := map[string]*entry{}
	updates := make(chan phoneUpdate, 16)
	poll := time.NewTicker(3 * time.Second)
	defer poll.Stop()
	lastErr := ""
	scan := func() {
		ds, err := m.adb.devices(ctx)
		if err != nil {
			if ctx.Err() == nil && err.Error() != lastErr {
				lastErr = err.Error()
				log.Print("panel del teléfono: ", err)
			}
			return
		}
		lastErr = ""
		present := map[string]bool{}
		for _, d := range ds {
			if !m.cfg.wanted(d.serial) {
				continue
			}
			present[d.serial] = true
			name := d.model
			if name == "" {
				name = d.serial
			}
			st := m.status[d.serial]
			st.Serial, st.Name = d.serial, clean(name)
			a := active[d.serial]
			if a != nil && a.transport != d.transport {
				// Cable desconectado y conectado entre dos consultas.
				a.transport, a.bye = d.transport, false
				if a.cancel != nil {
					a.cancel()
				}
			}
			switch {
			case d.state != "device":
				st.OK, st.State = false, phoneStateText(d.state)
				if a != nil && a.cancel != nil {
					a.cancel()
				}
			case a == nil:
				a = &entry{transport: d.transport}
				active[d.serial] = a
				fallthrough
			case a.cancel == nil && !a.bye && time.Now().After(a.retry):
				var sctx context.Context
				sctx, a.cancel = context.WithCancel(ctx)
				if st.State == "" || !strings.HasPrefix(st.State, "error") {
					st.OK, st.State = false, "preparando la app"
				}
				go func() {
					bye, err := m.session(sctx, d.serial, updates)
					u := phoneUpdate{serial: d.serial, done: true, bye: bye, state: "reconectando"}
					if err != nil {
						u.state = "error: " + clean(err.Error())
					}
					select {
					case updates <- u:
					case <-ctx.Done():
					}
				}()
			}
			m.status[d.serial] = st
		}
		for s, a := range active {
			if !present[s] {
				if a.cancel != nil {
					a.cancel()
				}
				a.bye = false // volver a conectar el cable reabre el panel
				if a.cancel == nil {
					delete(active, s)
				}
			}
		}
		for s := range m.status {
			if !present[s] {
				log.Printf("panel del teléfono: %s desconectado", m.status[s].Name)
				delete(m.status, s)
			}
		}
		m.publish()
	}
	scan()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			scan()
		case u := <-updates:
			st, present := m.status[u.serial]
			if u.done {
				a := active[u.serial]
				a.cancel()
				a.cancel, a.retry = nil, time.Now().Add(3*time.Second)
				a.bye = u.bye && present
				if u.bye {
					u.state = "cerrado en el teléfono; reconecta el cable para volver a abrirlo"
				}
			}
			if present && st.State != u.state {
				st.OK, st.State = u.ok, u.state
				m.status[u.serial] = st
				log.Printf("panel del teléfono: %s: %s", st.Name, st.State)
				m.publish()
			}
		}
	}
}

func (m *phoneManager) publish() {
	out := make([]PhoneStatus, 0, len(m.status))
	for _, s := range m.status {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b PhoneStatus) int { return strings.Compare(a.Serial, b.Serial) })
	m.e.mu.Lock()
	m.e.phones = out
	m.e.mu.Unlock()
}

var reVersionCode = regexp.MustCompile(`versionCode=(\d+)`)

// session deja el panel funcionando y no vuelve hasta que se corta.
func (m *phoneManager) session(ctx context.Context, serial string, updates chan<- phoneUpdate) (bye bool, err error) {
	run := func(d time.Duration, args ...string) (string, error) {
		return m.adb.run(ctx, d, append([]string{"-s", serial}, args...)...)
	}
	sdk, err := run(20*time.Second, "shell", "getprop", "ro.build.version.sdk")
	if err != nil {
		return false, err
	}
	if n, _ := strconv.Atoi(sdk); n < 19 {
		return false, fmt.Errorf("se necesita Android 4.4 o superior (el teléfono tiene API %q)", sdk)
	}
	info, err := run(30*time.Second, "shell", "dumpsys", "package", panelPackage)
	if err != nil {
		return false, err
	}
	have := ""
	if v := reVersionCode.FindStringSubmatch(info); v != nil {
		have = v[1]
	}
	if have != strings.TrimSpace(panelVersionText) {
		if err := installPanel(run); err != nil {
			return false, err
		}
	}
	if out, err := run(30*time.Second, "shell", "am", "start", "-n", panelPackage+"/.MainActivity"); err != nil {
		return false, err
	} else if strings.Contains(out, "Error") {
		return false, errors.New(clean(out))
	}
	out, err := run(20*time.Second, "forward", "tcp:0", panelSocket)
	if err != nil {
		return false, err
	}
	port, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return false, fmt.Errorf("adb forward devolvió %q", clean(out))
	}
	defer func() {
		// ctx puede estar cancelado; si el cable ya no está, adb lo retira solo.
		m.adb.run(context.Background(), 5*time.Second, "-s", serial, "forward", "--remove", fmt.Sprintf("tcp:%d", port))
	}()

	// adb acepta la conexión aunque la app aún no escuche: se reintenta hasta el saludo.
	for deadline := time.Now().Add(30 * time.Second); ; {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 5*time.Second)
		if err != nil {
			return false, err
		}
		greeted, bye, err := servePanel(ctx, conn, time.Duration(m.e.cfg.IntervalSec)*time.Second, m.e.panelFrames, func() {
			select {
			case updates <- phoneUpdate{serial: serial, ok: true, state: "mostrando métricas"}:
			case <-ctx.Done():
			}
		})
		if greeted || ctx.Err() != nil {
			return bye, nil
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("la app no responde: %w", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func installPanel(run func(time.Duration, ...string) (string, error)) error {
	dir, err := os.MkdirTemp("", "srvmon")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	apk := filepath.Join(dir, "panel.apk")
	if err := os.WriteFile(apk, panelAPK, 0o600); err != nil {
		return err
	}
	install := func() (string, error) {
		out, err := run(3*time.Minute, "install", "-r", apk)
		if err == nil && !strings.Contains(out, "Success") { // adb antiguo no devuelve error
			err = errors.New("instalación rechazada: " + clean(out))
		}
		return out, err
	}
	out, err := install()
	if strings.Contains(out, "INSTALL_FAILED_UPDATE_INCOMPATIBLE") || strings.Contains(out, "INCONSISTENT_CERTIFICATES") {
		// Versión firmada con otra clave. La app no guarda datos: se puede reemplazar.
		if _, err := run(time.Minute, "uninstall", panelPackage); err != nil {
			return err
		}
		_, err = install()
	}
	return err
}

// servePanel envía una línea JSON por intervalo y espera la confirmación de cada una.
func servePanel(ctx context.Context, conn net.Conn, every time.Duration, frame func() panelData, ready func()) (greeted, bye bool, err error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	r := bufio.NewReaderSize(conn, 256)
	read := func(d time.Duration) (string, error) {
		conn.SetReadDeadline(time.Now().Add(d))
		b, err := r.ReadSlice('\n') // falla si la línea no cabe: nadie legítimo envía tanto
		return strings.TrimSpace(string(b)), err
	}
	hello, err := read(5 * time.Second)
	if err != nil {
		return false, false, err
	}
	if !strings.HasPrefix(hello, "srvmon ") {
		return false, false, errors.New("saludo desconocido")
	}
	ready()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		b, err := json.Marshal(frame())
		if err != nil {
			return true, false, err
		}
		conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := conn.Write(append(b, '\n')); err != nil {
			// «bye» puede haber llegado justo antes del corte.
			l, _ := read(time.Second)
			return true, l == "bye", err
		}
		for {
			l, err := read(20 * time.Second)
			if l == "bye" {
				return true, true, nil
			}
			if err != nil {
				return true, false, err
			}
			if l == "ok" {
				break
			}
		}
		select {
		case <-ctx.Done():
			return true, false, nil
		case <-t.C:
		}
	}
}

type panelRow struct {
	L string `json:"l"`
	R string `json:"r"`
	C string `json:"c,omitempty"`
}

type panelDisk struct {
	Name string  `json:"name"`
	Text string  `json:"text"`
	Pct  float64 `json:"pct"`
}

// panelFrame lleva los textos ya formateados: la app solo dibuja.
type panelData struct {
	Servers []panelFrame `json:"servers"`
}

type panelFrame struct {
	Online     bool        `json:"online"`
	Host       string      `json:"host"`
	Clock      string      `json:"clock"`
	Uptime     string      `json:"uptime"`
	Alert      string      `json:"alert,omitempty"`
	AlertLevel string      `json:"alert_level,omitempty"`
	CPU        string      `json:"cpu"`
	Load       string      `json:"load"`
	Mem        string      `json:"mem"`
	MemText    string      `json:"mem_text"`
	Rx         string      `json:"rx"`
	Tx         string      `json:"tx"`
	IO         string      `json:"io"`
	Slots      int         `json:"slots"`
	CPUHist    []int       `json:"cpu_hist"`
	MemHist    []int       `json:"mem_hist"`
	RxHist     []int       `json:"rx_hist"`
	TxHist     []int       `json:"tx_hist"`
	Disks      []panelDisk `json:"disks"`
	Procs      []panelRow  `json:"procs"`
	Services   []panelRow  `json:"services"`
	Logins     string      `json:"logins"`
	Failures   string      `json:"failures"`
	Sessions   string      `json:"sessions"`
	Access     []panelRow  `json:"access"`
}

func newPanelFrame(src interface {
	Snapshot() (Snapshot, error)
	History(string) ([]Point, error)
	Logs(string, int) ([]LogEntry, error)
	Alerts() ([]Alert, error)
}) panelFrame {
	s, _ := src.Snapshot()
	hist, _ := src.History("15m")
	logs, _ := src.Logs(KindAccess, 200)
	alerts, _ := src.Alerts()
	m := s.Metrics
	f := panelFrame{Host: s.Host.Name, Clock: time.Now().Format("15:04"), Uptime: fmtUptime(m.Uptime), Slots: panelSlots,
		CPU: fmt.Sprintf("%.0f", m.CPU), Mem: fmt.Sprintf("%.0f", m.MemPct),
		MemText: fmtBytes(float64(m.MemUsed)) + " de " + fmtBytes(float64(m.MemTotal)),
		Rx:      fmtBytes(m.NetRx) + "/s", Tx: fmtBytes(m.NetTx) + "/s",
		IO:     "leer " + fmtBytes(m.DiskRead) + "/s · escribir " + fmtBytes(m.DiskWrite) + "/s",
		Load:   fmt.Sprintf("%d núcleos", s.Host.Cores),
		Logins: strconv.Itoa(s.Access.Success), Failures: strconv.Itoa(s.Access.Failures), Sessions: strconv.Itoa(len(s.Sessions))}
	if len(m.Load) == 3 {
		f.Load = fmt.Sprintf("carga %.2f · %.2f · %.2f", m.Load[0], m.Load[1], m.Load[2])
	}
	for _, p := range hist[max(0, len(hist)-panelSlots):] {
		f.CPUHist = append(f.CPUHist, int(p.CPU+.5))
		f.MemHist = append(f.MemHist, int(p.Mem+.5))
		f.RxHist = append(f.RxHist, int(p.Rx))
		f.TxHist = append(f.TxHist, int(p.Tx))
	}
	for _, d := range m.Disks {
		f.Disks = append(f.Disks, panelDisk{d.Mount, fmt.Sprintf("%s de %s · %.0f%%", fmtBytes(float64(d.Used)), fmtBytes(float64(d.Total)), d.Pct), d.Pct})
	}
	// Con poco sitio importan antes los discos más llenos.
	slices.SortStableFunc(f.Disks, func(a, b panelDisk) int {
		if a.Pct > b.Pct {
			return -1
		} else if a.Pct < b.Pct {
			return 1
		}
		return 0
	})
	for _, p := range m.Procs {
		f.Procs = append(f.Procs, panelRow{L: p.Name, R: fmt.Sprintf("%.1f%% · %s", p.CPU, fmtBytes(float64(p.Mem)))})
	}
	for _, v := range s.Services {
		c := "bad"
		if v.Up {
			c = "good"
		}
		f.Services = append(f.Services, panelRow{v.Name, v.State, c})
	}
	for i := len(logs) - 1; i >= 0 && len(f.Access) < 20; i-- {
		a := logs[i].Access
		if a == nil {
			continue
		}
		what, c := "", ""
		switch a.Action {
		case ActLogin:
			what, c = "entró", "good"
		case ActFailure:
			what, c = "falló", "bad"
		case ActLogout:
			what, c = "salió", "off"
		case ActAccount:
			what, c = "cuenta", "warn"
		default:
			continue
		}
		t := time.UnixMilli(logs[i].Time)
		when := t.Format("15:04")
		if time.Since(t) > 20*time.Hour {
			when = t.Format("02/01 15:04")
		}
		f.Access = append(f.Access, panelRow{fmt.Sprintf("%s  %s %s · %s", when, a.User, what, a.Service), a.IP, c})
	}
	best := -1
	for i := len(alerts) - 1; i >= 0; i-- {
		a := alerts[i]
		recent := a.State == "event" && time.Since(time.UnixMilli(a.Start)) < 30*time.Second
		if (a.State == "active" || recent) && levelRank(a.Level) > best {
			best = levelRank(a.Level)
			f.Alert, f.AlertLevel = a.Title+": "+a.Message, a.Level
		}
	}
	return f
}

// cmdPhone diagnostica la conexión con el teléfono.
func cmdPhone(ctx context.Context, cfg PhoneConfig) error {
	path, err := findADB(cfg)
	if err != nil {
		return fmt.Errorf("%w. %s", err, adbHint())
	}
	fmt.Println("adb:", path)
	if !cfg.Enabled {
		fmt.Println("El panel está desactivado en la configuración: actívalo con `srvmon install --phone`.")
	}
	// Sin el servicio no hay panel; además, consultar adb aquí abriría un servidor
	// con la clave de este usuario en lugar de la del servicio.
	if st := serviceStatus("srvmon"); !st.Up {
		return fmt.Errorf("el servicio srvmon no está funcionando (%s), por eso no hay panel. Mira el motivo con: %s", st.State, serviceLogHint())
	}
	fmt.Println("servicio: activo")
	ds, err := adb{path}.devices(ctx)
	if err != nil {
		return err
	}
	if len(ds) == 0 {
		fmt.Println("No se detecta ningún teléfono con depuración USB. Comprueba que esté activada y que el cable sea de datos.")
		fmt.Println("En Honor y Huawei activa también «Permitir depuración ADB en modo solo carga», o elige «Transferir archivos» al conectar.")
	}
	for _, d := range ds {
		st := "autorizado"
		if d.state != "device" {
			st = phoneStateText(d.state)
		} else if !cfg.wanted(d.serial) {
			st = "ignorado (no está en phone.serials)"
		}
		fmt.Printf("%s  %s  %s\n", d.serial, d.model, st)
	}
	return nil
}
