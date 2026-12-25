package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	cGood   = lipgloss.AdaptiveColor{Light: "#006c10", Dark: "#53c556"}
	cWarn   = lipgloss.AdaptiveColor{Light: "#a86400", Dark: "#fbb315"}
	cBad    = lipgloss.AdaptiveColor{Light: "#c02a2b", Dark: "#eb6263"}
	cAccent = lipgloss.AdaptiveColor{Light: "#2370cd", Dark: "#6aabf1"}
	cMuted  = lipgloss.AdaptiveColor{Light: "#666666", Dark: "#9c9c9c"}

	stGood   = lipgloss.NewStyle().Foreground(cGood)
	stWarn   = lipgloss.NewStyle().Foreground(cWarn)
	stBad    = lipgloss.NewStyle().Foreground(cBad)
	stCrit   = lipgloss.NewStyle().Foreground(cBad).Bold(true)
	stAccent = lipgloss.NewStyle().Foreground(cAccent)
	stMuted  = lipgloss.NewStyle().Foreground(cMuted)
	stBold   = lipgloss.NewStyle().Bold(true)
)

func fmtBytes(b float64) string {
	u := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for b >= 1024 && i < len(u)-1 {
		b /= 1024
		i++
	}
	if i == 0 || b >= 100 {
		return fmt.Sprintf("%.0f %s", b, u[i])
	}
	return fmt.Sprintf("%.1f %s", b, u[i])
}

func fmtUptime(s uint64) string {
	d, h, m := s/86400, s/3600%24, s/60%60
	if d > 0 {
		return fmt.Sprintf("%d d %d h", d, h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

func fmtTime(ms int64) string {
	t := time.UnixMilli(ms)
	if t.Year() != time.Now().Year() {
		return t.Format("02/01/2006 15:04")
	}
	return t.Format("02/01 15:04:05")
}

// fit ajusta un texto a un ancho exacto de celdas.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func pctStyle(p float64) lipgloss.Style {
	switch {
	case p >= 90:
		return stBad
	case p >= 75:
		return stWarn
	}
	return stAccent
}

func bar(p float64, w int) string {
	n := min(w, max(0, int(p/100*float64(w)+0.5)))
	return pctStyle(p).Render(strings.Repeat("█", n)) + stMuted.Render(strings.Repeat("░", w-n))
}

func levelLabel(l string) string {
	switch l {
	case "critical":
		return stCrit.Render("CRÍTICO")
	case "error":
		return stBad.Render("ERROR  ")
	case "warning":
		return stWarn.Render("AVISO  ")
	}
	return stMuted.Render("INFO   ")
}

func actionLabel(a string) string {
	switch a {
	case ActLogin:
		return stGood.Render("✓ ACCESO")
	case ActFailure:
		return stBad.Render("✗ FALLO ")
	case ActLogout:
		return stMuted.Render("← SALIDA")
	case ActPrivilege:
		return stWarn.Render("# SUDO  ")
	}
	return stWarn.Render("! CUENTA")
}

func accessLine(l LogEntry) string {
	a := l.Access
	return fmt.Sprintf("%s  %s  %s %s %s %s", stMuted.Render(fmtTime(l.Time)), actionLabel(a.Action),
		fit(a.Service, 9), fit(a.User, 18), fit(a.IP, 16), l.Message)
}

func logLine(l LogEntry) string {
	return fmt.Sprintf("%s  %s  %s %s", stMuted.Render(fmtTime(l.Time)), levelLabel(l.Level), stAccent.Render(fit(l.Source, 22)), l.Message)
}

func alertLine(a Alert) string {
	st := stMuted.Render("        ")
	switch a.State {
	case "active":
		st = stBad.Render("ACTIVA  ")
	case "resolved":
		st = stGood.Render("RESUELTA")
	}
	return fmt.Sprintf("%s  %s  %s  %s %s", stMuted.Render(fmtTime(a.Start)), levelLabel(a.Level), st, stBold.Render(a.Title+":"), a.Message)
}

func printStatus(s Snapshot, alerts []Alert) string {
	var b strings.Builder
	m := s.Metrics
	line := func(name string, pct float64, extra string) {
		fmt.Fprintf(&b, "  %s %s %5.1f%%  %s\n", fit(name, 10), bar(pct, 24), pct, stMuted.Render(extra))
	}
	fmt.Fprintf(&b, "%s  %s\n\n", stBold.Render(s.Host.Name), stMuted.Render(s.Host.OS+" · activo "+fmtUptime(m.Uptime)))
	extra := fmt.Sprintf("%d núcleos", s.Host.Cores)
	if len(m.Load) == 3 {
		extra += fmt.Sprintf(" · carga %.2f %.2f %.2f", m.Load[0], m.Load[1], m.Load[2])
	}
	line("CPU", m.CPU, extra)
	line("Memoria", m.MemPct, fmtBytes(float64(m.MemUsed))+" de "+fmtBytes(float64(m.MemTotal)))
	for _, d := range m.Disks {
		line(d.Mount, d.Pct, fmtBytes(float64(d.Used))+" de "+fmtBytes(float64(d.Total)))
	}
	fmt.Fprintf(&b, "\n  %s ↓ %s/s  ↑ %s/s\n", fit("Red", 10), fmtBytes(m.NetRx), fmtBytes(m.NetTx))
	fmt.Fprintf(&b, "  %s lectura %s/s  escritura %s/s\n", fit("E/S disco", 10), fmtBytes(m.DiskRead), fmtBytes(m.DiskWrite))
	fmt.Fprintf(&b, "\n  %s %d correctos, %s\n", fit("Accesos 24 h", 14), s.Access.Success, failCount(s.Access.Failures))
	for _, u := range s.Sessions {
		fmt.Fprintf(&b, "  %s %s %s\n", fit("Sesión", 14), u.User, stMuted.Render(strings.TrimSpace(u.From+" "+u.TTY+" "+u.State)))
	}
	for _, v := range s.Services {
		st := stBad.Render("✗ " + v.State)
		if v.Up {
			st = stGood.Render("✓ " + v.State)
		}
		fmt.Fprintf(&b, "  %s %s %s\n", fit("Servicio", 14), v.Name, st)
	}
	for _, p := range s.Phones {
		st := stWarn.Render(p.State)
		if p.OK {
			st = stGood.Render("✓ " + p.State)
		}
		fmt.Fprintf(&b, "  %s %s %s\n", fit("Teléfono", 14), p.Name, st)
	}
	for _, a := range alerts {
		if a.State == "active" {
			fmt.Fprintf(&b, "  %s\n", alertLine(a))
		}
	}
	for _, w := range s.Warnings {
		fmt.Fprintf(&b, "\n  %s\n", stWarn.Render("! "+w))
	}
	return b.String()
}

func failCount(n int) string {
	s := fmt.Sprintf("%d fallidos", n)
	if n > 0 {
		return stBad.Render(s)
	}
	return s
}

func printJSON(v any) error {
	return json.NewEncoder(os.Stdout).Encode(v)
}

func query(ctx context.Context, cmd string, o options) error {
	path := findConfig(o.config)
	var src Source
	if o.url != "" {
		pw := os.Getenv("SRVMON_PASSWORD")
		if pw == "" {
			var err error
			if pw, err = readSecret("Contraseña de " + o.url + ": "); err != nil {
				return err
			}
		}
		r, err := newRemote(o.url, pw)
		if err != nil {
			return err
		}
		src = r
	} else {
		cfg, _, err := loadConfig(path)
		if errors.Is(err, fs.ErrPermission) {
			cfg = defaultConfig()
		} else if err != nil {
			return err
		}
		if cmd == "alerts" {
			if _, err := os.Stat(systemConfigPath()); o.config == "" && errors.Is(err, fs.ErrPermission) {
				return errNeedAdmin
			}
			return localAlerts(ctx, filepath.Join(stateDir(path), "alerts.jsonl"), o)
		}
		if cmd == "tui" {
			fmt.Fprintln(os.Stderr, "Leyendo registros…")
		}
		e := newEngine(cfg, "")
		// Las alertas ya disparadas por el servicio se muestran como historial.
		if cmd == "tui" {
			e.alerts.alerts, _ = readAlerts(filepath.Join(stateDir(path), "alerts.jsonl"))
		}
		e.run(ctx)
		src = e
	}

	// Suscribirse antes de leer el historial evita huecos con -f.
	var events <-chan Event
	if o.follow || o.watch {
		events = src.Subscribe(ctx)
	}
	switch cmd {
	case "tui":
		return runTUI(ctx, src)
	case "status":
		show := func(s Snapshot) error {
			if o.json {
				return printJSON(s)
			}
			al, _ := src.Alerts()
			if o.watch {
				fmt.Print("\x1b[H\x1b[2J")
			}
			fmt.Print(printStatus(s, al))
			return nil
		}
		s, err := src.Snapshot()
		if err != nil {
			return err
		}
		if err := show(s); err != nil || !o.watch {
			return err
		}
		for ev := range events {
			if ev.Snapshot != nil {
				if err := show(*ev.Snapshot); err != nil {
					return err
				}
			}
		}
	case "access", "logs":
		kind := KindSystem
		if cmd == "access" {
			kind = KindAccess
		}
		match := func(l LogEntry) bool {
			if l.Kind != kind {
				return false
			}
			if kind == KindSystem {
				return !o.errors || l.Level == "error" || l.Level == "critical"
			}
			return (!o.failed || l.Access.Action == ActFailure) && (o.user == "" || strings.EqualFold(l.Access.User, o.user)) &&
				(o.ip == "" || l.Access.IP == o.ip)
		}
		show := func(l LogEntry) error {
			if o.json {
				return printJSON(l)
			}
			line := logLine(l)
			if kind == KindAccess {
				line = accessLine(l)
			}
			_, err := fmt.Println(line)
			return err
		}
		all, err := src.Logs(kind, maxAccess)
		if err != nil {
			return err
		}
		var ls []LogEntry
		var lastID int64
		for _, l := range all {
			lastID = max(lastID, l.ID)
			if match(l) {
				ls = append(ls, l)
			}
		}
		if o.n >= 0 && len(ls) > o.n {
			ls = ls[len(ls)-o.n:]
		}
		for _, l := range ls {
			if err := show(l); err != nil {
				return err
			}
		}
		if s, err := src.Snapshot(); err == nil {
			for _, w := range s.Warnings {
				fmt.Fprintln(os.Stderr, stWarn.Render("! "+w))
			}
		}
		for ev := range orClosed(events) {
			if ev.Log != nil && ev.Log.ID > lastID && match(*ev.Log) {
				if err := show(*ev.Log); err != nil {
					return err
				}
			}
		}
	case "alerts":
		as, err := src.Alerts()
		if err != nil {
			return err
		}
		if err := showAlerts(as, o); err != nil {
			return err
		}
		for ev := range orClosed(events) {
			if ev.Alert != nil {
				if err := showAlerts([]Alert{*ev.Alert}, o); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// orClosed evita bloquearse en un canal nil cuando no se usa -f.
func orClosed(ch <-chan Event) <-chan Event {
	if ch != nil {
		return ch
	}
	c := make(chan Event)
	close(c)
	return c
}

func showAlerts(as []Alert, o options) error {
	if o.n >= 0 && len(as) > o.n {
		as = as[len(as)-o.n:]
	}
	for _, a := range as {
		var err error
		if o.json {
			err = printJSON(a)
		} else {
			_, err = fmt.Println(alertLine(a))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var errNeedAdmin = errors.New("el historial de alertas del servicio requiere permisos de administrador (o usa --url)")

// localAlerts lee el historial que guarda el servicio de este equipo.
func localAlerts(ctx context.Context, file string, o options) error {
	as, err := readAlerts(file)
	if errors.Is(err, fs.ErrPermission) {
		return errNeedAdmin
	}
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "Aún no hay alertas: las genera el servicio (`srvmon serve` o `srvmon install`).")
		err = nil
	}
	if err != nil {
		return err
	}
	if err := showAlerts(as, o); err != nil || !o.follow {
		return err
	}
	for ctx.Err() == nil {
		err := followFile(ctx, file, 0, func(s string, live bool) {
			var a Alert
			if live && json.Unmarshal([]byte(s), &a) == nil {
				showAlerts([]Alert{a}, options{n: 1, json: o.json})
			}
		})
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
	return nil
}
