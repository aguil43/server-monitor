package main

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	finePoints   = 3600 // ~2 h a 2 s
	coarsePoints = 1440 // 24 h a 1 min
	maxAccess    = 10000
	maxSystem    = 3000
)

// Engine reúne métricas, logs y alertas del equipo local.
type Engine struct {
	cfg   Config
	start time.Time
	host  HostInfo
	col   *collector

	mu       sync.RWMutex
	metrics  Metrics
	fine     []Point
	coarse   []Point
	bucket   []Point
	logs     map[string][]LogEntry
	nextID   int64
	sessions []Session
	services []ServiceStatus
	warnings []string
	phones   []PhoneStatus
	summary  AccessSummary
	subs     map[chan Event]struct{}

	alerts  *alertManager
	mirrors []*mirror // otros servidores; fijo tras arrancar
}

func newEngine(cfg Config, alertFile string) *Engine {
	e := &Engine{cfg: cfg, start: time.Now(), host: readHost(), col: newCollector(),
		logs: map[string][]LogEntry{}, subs: map[chan Event]struct{}{}}
	e.alerts = newAlertManager(cfg, alertFile, func(a Alert) { e.publish(Event{Alert: &a}) })
	return e
}

// run carga el historial de logs y arranca los bucles. Bloquea hasta tener la
// primera muestra; después trabaja en segundo plano.
func (e *Engine) run(ctx context.Context) {
	startLogs(ctx, e, maxAccess)
	for _, f := range e.cfg.LogFiles {
		go tailFile(ctx, e, f)
	}
	// Las tasas necesitan un intervalo mínimo entre lecturas.
	if d := 500*time.Millisecond - time.Since(e.col.last); d > 0 {
		time.Sleep(d)
	}
	e.slowTick()
	e.tick()
	go func() {
		fast := time.NewTicker(time.Duration(e.cfg.IntervalSec) * time.Second)
		slow := time.NewTicker(5 * time.Second)
		defer fast.Stop()
		defer slow.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-slow.C:
				e.slowTick()
			case <-fast.C:
				e.tick()
			}
		}
	}()
}

func (e *Engine) tick() {
	m := e.col.sample()
	p := Point{m.Time, m.CPU, m.MemPct, m.NetRx, m.NetTx, m.DiskRead, m.DiskWrite}
	e.mu.Lock()
	e.metrics = m
	e.fine = trim(append(e.fine, p), finePoints)
	if len(e.bucket) > 0 && e.bucket[0].T/60000 != p.T/60000 {
		e.coarse = trim(append(e.coarse, average(e.bucket)), coarsePoints)
		e.bucket = e.bucket[:0]
	}
	e.bucket = append(e.bucket, p)
	services := e.services
	e.mu.Unlock()
	e.alerts.checkMetrics(m, services)
	s, _ := e.Snapshot()
	e.publish(Event{Snapshot: &s})
}

func (e *Engine) slowTick() {
	sessions := readSessions()
	services := make([]ServiceStatus, 0, len(e.cfg.Services))
	for _, n := range e.cfg.Services {
		services = append(services, serviceStatus(n))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessions, e.services = sessions, services
	e.summary = summarize(e.logs[KindAccess], time.Now().Add(-24*time.Hour).UnixMilli())
}

func trim[T any](s []T, max int) []T {
	if len(s) > max+max/4 { // recorta por lotes para no copiar en cada muestra
		return append([]T(nil), s[len(s)-max:]...)
	}
	return s
}

func average(ps []Point) Point {
	var a Point
	n := float64(len(ps))
	for _, p := range ps {
		a.CPU += p.CPU / n
		a.Mem += p.Mem / n
		a.Rx += p.Rx / n
		a.Tx += p.Tx / n
		a.Read += p.Read / n
		a.Write += p.Write / n
	}
	a.T = ps[0].T
	return a
}

func summarize(logs []LogEntry, since int64) AccessSummary {
	s := AccessSummary{TopIPs: []IPCount{}}
	ips := map[string]*IPCount{}
	for i := len(logs) - 1; i >= 0; i-- {
		l := logs[i]
		if l.Time < since {
			break
		}
		switch l.Access.Action {
		case ActLogin:
			s.Success++
		case ActFailure:
			s.Failures++
			if ip := l.Access.IP; ip != "" {
				if ips[ip] == nil {
					ips[ip] = &IPCount{IP: ip, User: l.Access.User, Last: l.Time}
				}
				ips[ip].Count++
			}
		}
	}
	for _, c := range ips {
		s.TopIPs = append(s.TopIPs, *c)
	}
	sort.Slice(s.TopIPs, func(i, j int) bool {
		a, b := s.TopIPs[i], s.TopIPs[j]
		return a.Count > b.Count || a.Count == b.Count && a.Last > b.Last
	})
	if len(s.TopIPs) > 8 {
		s.TopIPs = s.TopIPs[:8]
	}
	return s
}

// addLog registra una entrada; live indica que acaba de ocurrir (no es historial).
func (e *Engine) addLog(l LogEntry, live bool) {
	l.Message, l.Source = clean(l.Message), clean(l.Source)
	if l.Access != nil {
		a := *l.Access
		a.User, a.IP, a.Method = clean(a.User), clean(a.IP), clean(a.Method)
		l.Access = &a
	}
	for _, x := range e.cfg.LogExclude {
		if x != "" && strings.Contains(l.Message, x) {
			return
		}
	}
	if l.Time == 0 {
		l.Time = time.Now().UnixMilli()
	}
	max := maxSystem
	if l.Kind == KindAccess {
		max = maxAccess
	}
	e.mu.Lock()
	e.nextID++
	l.ID = e.nextID
	s := append(e.logs[l.Kind], l)
	// Varias fuentes pueden llegar algo desordenadas.
	for i := len(s) - 1; i > 0 && s[i-1].Time > s[i].Time; i-- {
		s[i-1], s[i] = s[i], s[i-1]
	}
	e.logs[l.Kind] = trim(s, max)
	e.mu.Unlock()
	if live {
		e.publish(Event{Log: &l})
		e.alerts.checkAccess(l)
	}
}

func (e *Engine) warn(msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, w := range e.warnings {
		if w == msg {
			return
		}
	}
	e.warnings = append(e.warnings, msg)
}

func (e *Engine) publish(ev Event) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for ch := range e.subs {
		select {
		case ch <- ev:
		default: // un cliente lento no debe frenar al resto
		}
	}
}

func (e *Engine) Snapshot() (Snapshot, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return Snapshot{Host: e.host, Metrics: e.metrics, Sessions: e.sessions, Access: e.summary,
		Services: e.services, Phones: append([]PhoneStatus{}, e.phones...), Warnings: append([]string{}, e.warnings...)}, nil
}

func (e *Engine) History(rng string) ([]Point, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	src, span := e.fine, 15*time.Minute
	switch rng {
	case "1h":
		span = time.Hour
	case "24h":
		src, span = e.coarse, 24*time.Hour
		if len(src) < 2 { // recién arrancado: aún no hay medias por minuto
			src = e.fine
		}
	}
	since := time.Now().Add(-span).UnixMilli()
	i := sort.Search(len(src), func(i int) bool { return src[i].T >= since })
	return append([]Point{}, src[i:]...), nil
}

func (e *Engine) Logs(kind string, limit int) ([]LogEntry, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.logs[kind]
	if limit > 0 && len(s) > limit {
		s = s[len(s)-limit:]
	}
	return append([]LogEntry{}, s...), nil
}

func (e *Engine) Alerts() ([]Alert, error) { return e.alerts.list(), nil }

func (e *Engine) Subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, 256)
	e.mu.Lock()
	e.subs[ch] = struct{}{}
	e.mu.Unlock()
	go func() {
		<-ctx.Done()
		e.mu.Lock()
		delete(e.subs, ch)
		e.mu.Unlock()
		close(ch)
	}()
	return ch
}
