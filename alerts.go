package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const maxAlerts = 500

func levelRank(l string) int {
	switch l {
	case "info":
		return 0
	case "warning":
		return 1
	case "critical":
		return 2
	}
	return -1
}

type alertManager struct {
	cfg    Config
	file   string // "" = sin persistencia
	emit   func(Alert)
	notify chan Alert

	mu       sync.Mutex
	alerts   []Alert
	since    map[string]time.Time // cuándo cambió la condición
	failures map[string][]int64   // ip -> instantes de fallos
	seq      int
}

func newAlertManager(cfg Config, file string, emit func(Alert)) *alertManager {
	m := &alertManager{cfg: cfg, file: file, emit: emit, notify: make(chan Alert, 100),
		since: map[string]time.Time{}, failures: map[string][]int64{}}
	if file != "" {
		m.alerts, _ = readAlerts(file)
		for i := range m.alerts { // se reevalúan desde cero al arrancar
			if m.alerts[i].State == "active" {
				m.alerts[i].State, m.alerts[i].End = "resolved", time.Now().UnixMilli()
			}
		}
		if err := m.rewrite(); err != nil {
			log.Printf("no se puede guardar el historial de alertas: %v", err)
			m.file = ""
		}
		go m.notifier() // solo notifica el servicio, no la TUI ni la CLI
	}
	return m
}

func readAlerts(file string) ([]Alert, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	idx := map[string]int{}
	var out []Alert
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var a Alert
		if json.Unmarshal(sc.Bytes(), &a) != nil || a.ID == "" {
			continue
		}
		if i, ok := idx[a.ID]; ok { // la última línea de cada alerta es la vigente
			out[i] = a
		} else {
			idx[a.ID] = len(out)
			out = append(out, a)
		}
	}
	if len(out) > maxAlerts {
		out = out[len(out)-maxAlerts:]
	}
	return out, sc.Err()
}

func (m *alertManager) rewrite() error {
	if err := os.MkdirAll(filepath.Dir(m.file), 0o700); err != nil {
		return err
	}
	var b bytes.Buffer
	for _, a := range m.alerts {
		j, _ := json.Marshal(a)
		b.Write(append(j, '\n'))
	}
	return os.WriteFile(m.file, b.Bytes(), 0o600)
}

// save guarda, difunde y notifica. Requiere m.mu.
func (m *alertManager) save(a Alert) {
	if m.file != "" {
		if f, err := os.OpenFile(m.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			j, _ := json.Marshal(a)
			f.Write(append(j, '\n'))
			f.Close()
		}
	}
	m.emit(a)
	if levelRank(a.Level) >= levelRank(m.cfg.Notify.MinLevel) {
		select {
		case m.notify <- a:
		default:
		}
	}
}

func (m *alertManager) raise(key, level, title, msg, state string) {
	now := time.Now()
	m.seq++
	a := Alert{ID: fmt.Sprintf("%d-%d", now.UnixMilli(), m.seq), Key: key, Level: level,
		Title: title, Message: msg, Start: now.UnixMilli(), State: state}
	m.alerts = trim(append(m.alerts, a), maxAlerts)
	m.save(a)
}

func (m *alertManager) active(key string) *Alert {
	for i := len(m.alerts) - 1; i >= 0; i-- {
		if m.alerts[i].Key == key && m.alerts[i].State == "active" {
			return &m.alerts[i]
		}
	}
	return nil
}

func (m *alertManager) resolve(a *Alert) {
	a.State, a.End = "resolved", time.Now().UnixMilli()
	m.save(*a)
}

// condition activa o resuelve una alerta cuando bad se mantiene durante hold.
func (m *alertManager) condition(key string, bad bool, hold time.Duration, level, title, msg string) {
	a := m.active(key)
	if bad == (a != nil) {
		delete(m.since, key)
		if a != nil && levelRank(level) > levelRank(a.Level) { // empeoró
			a.Level, a.Message = level, msg
			m.save(*a)
		}
		return
	}
	t, ok := m.since[key]
	if !ok {
		t = time.Now()
		m.since[key] = t
	}
	if time.Since(t) < hold {
		return
	}
	delete(m.since, key)
	if bad {
		m.raise(key, level, title, msg, "active")
	} else {
		m.resolve(a)
	}
}

func (m *alertManager) checkMetrics(s Metrics, services []ServiceStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cfg.Alerts
	hold := time.Duration(c.SustainedSec) * time.Second
	if c.CPUPercent > 0 {
		m.condition("cpu", s.CPU >= c.CPUPercent, hold, "warning", "CPU alta", fmt.Sprintf("Uso de CPU al %.0f%%", s.CPU))
	}
	if c.MemPercent > 0 {
		m.condition("mem", s.MemPct >= c.MemPercent, hold, "warning", "Memoria alta", fmt.Sprintf("Uso de memoria al %.0f%%", s.MemPct))
	}
	if c.DiskPercent > 0 {
		for _, d := range s.Disks {
			level := "warning"
			if d.Pct >= 95 {
				level = "critical"
			}
			m.condition("disk:"+d.Mount, d.Pct >= c.DiskPercent, 0, level, "Disco casi lleno",
				fmt.Sprintf("%s al %.0f%% (%s libres)", d.Mount, d.Pct, fmtBytes(float64(d.Total-min(d.Used, d.Total)))))
		}
	}
	for _, v := range services {
		m.condition("service:"+v.Name, !v.Up, 10*time.Second, "critical", "Servicio caído", fmt.Sprintf("%s está %s", v.Name, v.State))
	}
	// Olvida fallos antiguos y cierra los ataques que han parado.
	for ip := range m.failures {
		if m.recentFailures(ip) == 0 {
			delete(m.failures, ip)
			if a := m.active("brute:" + ip); a != nil {
				m.resolve(a)
			}
		}
	}
}

// checkServer alerta si otro servidor vigilado deja de responder.
func (m *alertManager) checkServer(name string, up bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hold := time.Minute // un reinicio del servicio no merece alerta
	if up {
		hold = 0
	}
	m.condition("server:"+name, !up, hold, "critical", "Servidor sin respuesta", name+" no responde")
}

func (m *alertManager) recentFailures(ip string) int {
	cut := time.Now().Add(-time.Duration(m.cfg.Alerts.BruteForceWindow) * time.Minute).UnixMilli()
	f := m.failures[ip]
	i := sort.Search(len(f), func(i int) bool { return f[i] >= cut })
	m.failures[ip] = f[i:]
	return len(f) - i
}

func (m *alertManager) checkAccess(l LogEntry) {
	if l.Access == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a := l.Access
	limit := m.cfg.Alerts.BruteForceCount
	switch a.Action {
	case ActFailure:
		if a.IP == "" {
			return
		}
		m.failures[a.IP] = append(m.failures[a.IP], time.Now().UnixMilli())
		if n := m.recentFailures(a.IP); n >= limit && m.active("brute:"+a.IP) == nil {
			m.raise("brute:"+a.IP, "warning", "Posible fuerza bruta",
				fmt.Sprintf("%d intentos fallidos por %s desde %s (último usuario: %s)", n, a.Service, a.IP, a.User), "active")
		}
	case ActLogin:
		if a.IP != "" && m.recentFailures(a.IP) >= limit {
			m.raise("breach:"+a.IP, "critical", "Acceso tras múltiples fallos",
				fmt.Sprintf("%s entró por %s desde %s después de %d intentos fallidos", a.User, a.Service, a.IP, len(m.failures[a.IP])), "event")
		} else if m.cfg.Alerts.OnLogin {
			m.raise("login", "info", "Nuevo acceso", l.Message, "event")
		}
	case ActAccount:
		level := "warning"
		if l.Level == "critical" {
			level = "critical"
		}
		m.raise("account", level, "Cambio de seguridad", l.Message, "event")
	}
}

func (m *alertManager) list() []Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Alert{}, m.alerts...)
}

func (m *alertManager) notifier() {
	n := m.cfg.Notify
	hostname, _ := os.Hostname()
	client := &http.Client{Timeout: 10 * time.Second}
	var sent []time.Time
	for a := range m.notify {
		if n.Webhook == "" && n.TelegramToken == "" {
			continue
		}
		// Máximo 20 por minuto: un ataque distribuido no debe inundar el canal.
		for len(sent) > 0 && time.Since(sent[0]) > time.Minute {
			sent = sent[1:]
		}
		if len(sent) >= 20 {
			continue
		}
		sent = append(sent, time.Now())
		icon := map[string]string{"info": "ℹ️", "warning": "⚠️", "critical": "🚨"}[a.Level]
		if a.State == "resolved" {
			icon = "✅ Resuelto:"
		}
		text := fmt.Sprintf("%s [%s] %s — %s", icon, hostname, a.Title, a.Message)
		if n.Webhook != "" {
			// "text" lo usa Slack y "content" Discord; "alert" es para integraciones propias.
			post(client, n.Webhook, map[string]any{"text": text, "content": text, "host": hostname, "alert": a,
				"allowed_mentions": map[string]any{"parse": []string{}}})
		}
		if n.TelegramToken != "" {
			post(client, "https://api.telegram.org/bot"+n.TelegramToken+"/sendMessage",
				map[string]any{"chat_id": n.TelegramChatID, "text": text})
		}
	}
}

func post(c *http.Client, target string, body any) {
	b, _ := json.Marshal(body)
	r, err := c.Post(target, "application/json", bytes.NewReader(b))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // la URL contiene el token: no va al log
			err = ue.Err
		}
		log.Printf("notificación no enviada: %v", err)
		return
	}
	r.Body.Close()
	if r.StatusCode >= 300 {
		log.Printf("notificación rechazada: HTTP %d", r.StatusCode)
	}
}
