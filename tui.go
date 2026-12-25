package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type (
	evMsg    Event
	endMsg   struct{}
	tickMsg  time.Time
	tuiModel struct {
		src    Source
		events <-chan Event
		w, h   int
		tab    int
		snap   Snapshot
		hist   []Point
		access []LogEntry
		system []LogEntry
		alerts []Alert
		scroll int // líneas desde el final
		filter bool
		search string
		typing bool
		seen   time.Time
	}
)

var tabNames = []string{"Resumen", "Accesos", "Logs", "Alertas"}

func runTUI(ctx context.Context, src Source) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := tuiModel{src: src, events: src.Subscribe(ctx), seen: time.Now()}
	var err error
	if m.snap, err = src.Snapshot(); err != nil {
		return err
	}
	var e1, e2, e3, e4 error
	m.hist, e1 = src.History("15m")
	m.access, e2 = src.Logs(KindAccess, 3000)
	m.system, e3 = src.Logs(KindSystem, 3000)
	m.alerts, e4 = src.Alerts()
	if err := errors.Join(e1, e2, e3, e4); err != nil {
		return err
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

func (m tuiModel) wait() tea.Msg {
	ev, ok := <-m.events
	if !ok {
		return endMsg{}
	}
	return evMsg(ev)
}

func tick() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

func (m tuiModel) Init() tea.Cmd { return tea.Batch(m.wait, tick()) }

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = v.Width, v.Height
	case tickMsg:
		return m, tick()
	case evMsg:
		m.seen = time.Now()
		switch {
		case v.Snapshot != nil:
			m.snap = *v.Snapshot
			s := m.snap.Metrics
			m.hist = trim(append(m.hist, Point{s.Time, s.CPU, s.MemPct, s.NetRx, s.NetTx, s.DiskRead, s.DiskWrite}), 1000)
		case v.Log != nil:
			if v.Log.Kind == KindAccess {
				m.access = trim(append(m.access, *v.Log), 3000)
			} else {
				m.system = trim(append(m.system, *v.Log), 3000)
			}
		case v.Alert != nil:
			found := false
			as := append([]Alert{}, m.alerts...)
			for i := range as {
				if as[i].ID == v.Alert.ID {
					as[i], found = *v.Alert, true
				}
			}
			if !found {
				as = append(as, *v.Alert)
			}
			m.alerts = as
		}
		return m, m.wait
	case tea.MouseMsg:
		if v.Button == tea.MouseButtonWheelUp {
			m.move(3)
		} else if v.Button == tea.MouseButtonWheelDown {
			m.move(-3)
		}
	case tea.KeyMsg:
		if m.typing {
			switch v.Type {
			case tea.KeyEnter:
				m.typing = false
			case tea.KeyEsc:
				m.typing, m.search = false, ""
			case tea.KeyBackspace:
				if r := []rune(m.search); len(r) > 0 {
					m.search = string(r[:len(r)-1])
				}
			case tea.KeyRunes, tea.KeySpace:
				m.search += string(v.Runes)
			case tea.KeyCtrlC:
				return m, tea.Quit
			}
			m.scroll = 0
			return m, nil
		}
		switch v.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "tab", "right", "l":
			m.tab, m.scroll = (m.tab+1)%4, 0
		case "shift+tab", "left", "h":
			m.tab, m.scroll = (m.tab+3)%4, 0
		case "1", "2", "3", "4":
			m.tab, m.scroll = int(v.String()[0]-'1'), 0
		case "up", "k":
			m.move(1)
		case "down", "j":
			m.move(-1)
		case "pgup":
			m.move(m.h - 6)
		case "pgdown":
			m.move(6 - m.h)
		case "home", "g":
			m.move(1 << 30)
		case "end", "G":
			m.scroll = 0
		case "f":
			m.filter, m.scroll = !m.filter, 0
		case "/":
			if m.tab > 0 {
				m.typing, m.search = true, ""
			}
		case "esc":
			m.search, m.filter = "", false
		}
	}
	return m, nil
}

func (m *tuiModel) move(n int) {
	m.scroll = max(0, min(m.scroll+n, len(m.lines())-m.listHeight()))
}

func (m tuiModel) listHeight() int { return max(1, m.h-5) }

func (m tuiModel) lines() []string {
	var out []string
	add := func(text string, line func() string) {
		if m.search == "" || strings.Contains(strings.ToLower(text), strings.ToLower(m.search)) {
			out = append(out, line())
		}
	}
	switch m.tab {
	case 1:
		for _, l := range m.access {
			if !m.filter || l.Access.Action == ActFailure {
				add(l.Message+" "+l.Access.IP, func() string { return accessLine(l) })
			}
		}
	case 2:
		for _, l := range m.system {
			if !m.filter || l.Level == "error" || l.Level == "critical" {
				add(l.Source+" "+l.Message, func() string { return logLine(l) })
			}
		}
	case 3:
		for _, a := range m.alerts {
			if !m.filter || a.State == "active" {
				add(a.Title+" "+a.Message, func() string { return alertLine(a) })
			}
		}
	}
	return out
}

func spark(vals []float64, w int, top float64) string {
	if len(vals) > w {
		vals = vals[len(vals)-w:]
	}
	if top <= 0 {
		for _, v := range vals {
			top = max(top, v)
		}
	}
	blocks := []rune("▁▂▃▄▅▆▇█")
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", max(0, w-len(vals))))
	for _, v := range vals {
		i := 0
		if top > 0 {
			i = min(7, max(0, int(v/top*7.99)))
		}
		b.WriteRune(blocks[i])
	}
	return stAccent.Render(b.String())
}

func (m tuiModel) series(f func(Point) float64) []float64 {
	out := make([]float64, len(m.hist))
	for i, p := range m.hist {
		out[i] = f(p)
	}
	return out
}

func box(title string, lines []string, w, h int) string {
	body := make([]string, 0, h)
	body = append(body, stBold.Render(fit(title, w-4)))
	for i := 0; i < h-3; i++ {
		s := ""
		if i < len(lines) {
			s = lines[i]
		}
		body = append(body, fit(s, w-4))
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cMuted).Padding(0, 1).
		Render(strings.Join(body, "\n"))
}

func (m tuiModel) overview() string {
	s, d := m.snap, m.snap.Metrics
	h := m.h - 3
	left, right := m.w/2, m.w-m.w/2
	sw := max(5, left-32)
	res := []string{
		fmt.Sprintf("CPU     %s %5.1f%%  %s", bar(d.CPU, 10), d.CPU, spark(m.series(func(p Point) float64 { return p.CPU }), sw, 100)),
		fmt.Sprintf("Memoria %s %5.1f%%  %s", bar(d.MemPct, 10), d.MemPct, spark(m.series(func(p Point) float64 { return p.Mem }), sw, 100)),
		"",
		fmt.Sprintf("Red ↓   %s %s", fit(fmtBytes(d.NetRx)+"/s", 17), spark(m.series(func(p Point) float64 { return p.Rx }), sw, 0)),
		fmt.Sprintf("Red ↑   %s %s", fit(fmtBytes(d.NetTx)+"/s", 17), spark(m.series(func(p Point) float64 { return p.Tx }), sw, 0)),
		fmt.Sprintf("Lectura %s %s", fit(fmtBytes(d.DiskRead)+"/s", 17), spark(m.series(func(p Point) float64 { return p.Read }), sw, 0)),
		fmt.Sprintf("Escrit. %s %s", fit(fmtBytes(d.DiskWrite)+"/s", 17), spark(m.series(func(p Point) float64 { return p.Write }), sw, 0)),
		"",
	}
	for _, k := range d.Disks {
		res = append(res, fmt.Sprintf("%s %s %5.1f%%  %s", fit(k.Mount, 14), bar(k.Pct, 10), k.Pct,
			stMuted.Render(fmtBytes(float64(k.Total-min(k.Used, k.Total)))+" libres")))
	}
	for _, v := range s.Services {
		st := stBad.Render("✗ " + v.State)
		if v.Up {
			st = stGood.Render("✓ " + v.State)
		}
		res = append(res, fit(v.Name, 14)+" "+st)
	}

	acc := []string{fmt.Sprintf("Últimas 24 h: %s · %s", stGood.Render(fmt.Sprintf("%d correctos", s.Access.Success)), failCount(s.Access.Failures))}
	for _, u := range s.Sessions {
		acc = append(acc, stGood.Render("● ")+u.User+stMuted.Render(" "+u.From+" "+u.TTY+" "+u.State))
	}
	for i, ip := range s.Access.TopIPs {
		if i == 3 {
			break
		}
		acc = append(acc, stBad.Render("✗ ")+ip.IP+stMuted.Render(fmt.Sprintf(" %d fallos, último: %s", ip.Count, ip.User)))
	}
	for i := len(m.alerts) - 1; i >= 0; i-- {
		if m.alerts[i].State == "active" {
			acc = append(acc, levelLabel(m.alerts[i].Level)+" "+m.alerts[i].Title+": "+m.alerts[i].Message)
		}
	}
	for _, w := range s.Warnings {
		acc = append(acc, stWarn.Render("! "+w))
	}

	procs := []string{stMuted.Render(fmt.Sprintf("%s %7s %9s", fit("PROCESO", right-24), "CPU", "MEMORIA"))}
	for _, p := range d.Procs {
		procs = append(procs, fmt.Sprintf("%s %6.1f%% %9s", fit(p.Name, right-24), p.CPU, fmtBytes(float64(p.Mem))))
	}
	var recent []string
	for i := len(m.access) - 1; i >= 0 && len(recent) < h; i-- {
		l := m.access[i]
		recent = append(recent, stMuted.Render(time.UnixMilli(l.Time).Format("15:04:05"))+" "+actionLabel(l.Access.Action)+" "+l.Message)
	}
	top := min(h/2+1, max(h/2, len(res)+3))
	return lipgloss.JoinHorizontal(lipgloss.Top,
		lipgloss.JoinVertical(lipgloss.Left, box("Recursos", res, left, top), box("Accesos recientes", recent, left, h-top)),
		lipgloss.JoinVertical(lipgloss.Left, box("Seguridad", acc, right, top), box("Procesos", procs, right, h-top)))
}

func (m tuiModel) View() string {
	if m.w < 60 || m.h < 16 {
		return "Amplía la terminal (mínimo 60×16). q para salir."
	}
	active := 0
	for _, a := range m.alerts {
		if a.State == "active" {
			active++
		}
	}
	tabs := ""
	for i, n := range tabNames {
		if i == 3 && active > 0 {
			n = fmt.Sprintf("%s (%d)", n, active)
		}
		n = fmt.Sprintf(" %d %s ", i+1, n)
		if i == m.tab {
			tabs += lipgloss.NewStyle().Reverse(true).Bold(true).Render(n)
		} else {
			tabs += stMuted.Render(n)
		}
	}
	state := stGood.Render("● en vivo")
	if time.Since(m.seen) > 10*time.Second {
		state = stBad.Render("○ sin conexión")
	}
	info := stBold.Render(m.snap.Host.Name) + stMuted.Render(" · activo "+fmtUptime(m.snap.Metrics.Uptime)+" · ") + state
	gap := m.w - lipgloss.Width(tabs) - lipgloss.Width(info)
	head := fit(tabs+strings.Repeat(" ", max(1, gap))+info, m.w)

	if m.tab == 0 {
		return head + "\n\n" + m.overview() + "\n" + stMuted.Render(fit("tab/1-4 cambiar vista · q salir", m.w))
	}
	lines, h := m.lines(), m.listHeight()
	end := max(0, len(lines)-m.scroll)
	view := append([]string{}, lines[max(0, end-h):end]...)
	if len(lines) == 0 {
		view = append(view, stMuted.Render("Nada que mostrar."))
	}
	for i := range view {
		view[i] = fit(view[i], m.w)
	}
	for len(view) < h {
		view = append(view, "")
	}
	what := []string{"", "solo fallos", "solo errores", "solo activas"}[m.tab]
	status := fmt.Sprintf("%d entradas", len(lines))
	if m.filter {
		status += " · " + what
	}
	if m.search != "" || m.typing {
		status += " · buscar: " + m.search
		if m.typing {
			status += "█"
		}
	}
	if m.scroll > 0 {
		status += " · pausado (G para volver al final)"
	}
	help := "tab vista · ↑↓ desplazar · / buscar · f " + what + " · esc limpiar · q salir"
	return head + "\n\n" + strings.Join(view, "\n") + "\n" + stAccent.Render(fit(status, m.w)) + "\n" + stMuted.Render(fit(help, m.w))
}
