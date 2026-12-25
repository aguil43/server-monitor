package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Otros servidores con srvmon que este equipo vigila y muestra en el teléfono.

type ServerConfig struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Password string `json:"password"`
}

// mirror mantiene una copia al día de un srvmon remoto e implementa Source, salvo
// Subscribe, sin hacer peticiones en cada lectura.
type mirror struct {
	cfg ServerConfig

	mu     sync.RWMutex
	online bool
	snap   Snapshot
	hist   []Point
	access []LogEntry
	alerts []Alert
}

const mirrorTimeout = 30 * time.Second // el remoto envía datos cada pocos segundos

func (m *mirror) Snapshot() (Snapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snap, nil
}

func (m *mirror) History(string) ([]Point, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return slices.Clone(m.hist), nil
}

func (m *mirror) Logs(kind string, limit int) ([]LogEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if kind != KindAccess {
		return nil, nil
	}
	return slices.Clone(m.access[max(0, len(m.access)-limit):]), nil
}

func (m *mirror) Alerts() ([]Alert, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return slices.Clone(m.alerts), nil
}

func (m *mirror) isOnline() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.online
}

func (m *mirror) setOnline(v bool) {
	m.mu.Lock()
	m.online = v
	m.mu.Unlock()
}

// run conecta y reconecta hasta que termina ctx.
func (m *mirror) run(ctx context.Context) {
	lastErr := ""
	var r *remote
	for ctx.Err() == nil {
		wait := 5 * time.Second
		var err error
		if r == nil {
			r, err = newRemote(m.cfg.URL, m.cfg.Password)
			if err != nil {
				r = nil
				var rejected loginError
				if errors.As(err, &rejected) {
					wait = time.Minute // insistir con una contraseña mala bloquearía la IP
				}
			}
		}
		if r != nil {
			if err = m.follow(ctx, r); err == nil {
				err = errors.New("conexión cerrada")
			}
		}
		if ctx.Err() != nil {
			return
		}
		m.setOnline(false)
		if err.Error() != lastErr {
			lastErr = err.Error()
			log.Printf("servidor %s: %s", m.cfg.Name, clean(lastErr))
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (m *mirror) follow(ctx context.Context, r *remote) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	snap, err := r.Snapshot() // lo primero: renueva la sesión si el otro se reinició
	if err != nil {
		return err
	}
	// El flujo se abre antes de cargar el historial para no perder nada en medio.
	events := make(chan Event, 256)
	go func() {
		defer close(events)
		r.stream(ctx, events)
	}()
	hist, err := r.History("15m")
	if err != nil {
		return err
	}
	access, err := r.Logs(KindAccess, 200)
	if err != nil {
		return err
	}
	alerts, err := r.Alerts()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.snap, m.hist, m.access, m.alerts, m.online = snap, hist, access, alerts, true
	m.mu.Unlock()
	log.Printf("servidor %s: conectado", m.cfg.Name)

	idle := time.NewTimer(mirrorTimeout)
	defer idle.Stop()
	for {
		select {
		case <-idle.C: // la red puede cortarse sin cerrar la conexión
			return errors.New("sin datos del servidor")
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			idle.Reset(mirrorTimeout)
			m.apply(ev)
		}
	}
}

func (m *mirror) apply(ev Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case ev.Snapshot != nil:
		m.snap = *ev.Snapshot
		s := m.snap.Metrics
		if n := len(m.hist); n == 0 || m.hist[n-1].T < s.Time {
			m.hist = trim(append(m.hist, Point{s.Time, s.CPU, s.MemPct, s.NetRx, s.NetTx, s.DiskRead, s.DiskWrite}), 450)
		}
	case ev.Log != nil && ev.Log.Kind == KindAccess && ev.Log.Access != nil:
		if !slices.ContainsFunc(m.access, func(l LogEntry) bool { return l.ID == ev.Log.ID }) {
			m.access = trim(append(m.access, *ev.Log), 200)
		}
	case ev.Alert != nil:
		if i := slices.IndexFunc(m.alerts, func(a Alert) bool { return a.ID == ev.Alert.ID }); i >= 0 {
			m.alerts[i] = *ev.Alert
		} else {
			m.alerts = trim(append(m.alerts, *ev.Alert), maxAlerts)
		}
	}
}

// watchServers sigue a los servidores configurados y alerta si dejan de responder.
func watchServers(ctx context.Context, e *Engine) {
	for _, c := range e.cfg.Servers {
		m := &mirror{cfg: c}
		e.mirrors = append(e.mirrors, m)
		go m.run(ctx)
	}
	if len(e.mirrors) == 0 {
		return
	}
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				for _, m := range e.mirrors {
					e.alerts.checkServer(m.cfg.Name, m.isOnline())
				}
			}
		}
	}()
}

// panelFrames reúne este equipo y los demás para el teléfono.
func (e *Engine) panelFrames() panelData {
	d := panelData{Servers: []panelFrame{newPanelFrame(e)}}
	d.Servers[0].Online = true
	for _, m := range e.mirrors {
		f := newPanelFrame(m)
		f.Host, f.Online = m.cfg.Name, m.isOnline()
		d.Servers = append(d.Servers, f)
	}
	return d
}

const serverUsage = `Uso:
  srvmon server list
  srvmon server add URL [--name NOMBRE]   pide la contraseña web de ese servidor
  srvmon server remove NOMBRE`

func cmdServer(path, action, arg, name string) error {
	c, _, err := loadConfig(path)
	if err != nil {
		return err
	}
	switch {
	case action == "list" && arg == "":
		if len(c.Servers) == 0 {
			fmt.Println("No hay otros servidores. Añade uno con: srvmon server add http://IP:PUERTO")
		}
		for _, s := range c.Servers {
			fmt.Printf("%s  %s\n", s.Name, s.URL)
		}
		return nil
	case action == "add" && arg != "":
		arg = strings.TrimRight(arg, "/")
		if u, err := url.Parse(arg); err == nil && u.User != nil {
			return errors.New("no pongas la contraseña en la URL: se pide aparte")
		}
		pw := os.Getenv("SRVMON_PASSWORD")
		if pw == "" {
			if pw, err = readSecret("Contraseña web de " + arg + ": "); err != nil {
				return err
			}
		}
		r, err := newRemote(arg, pw) // comprueba dirección y contraseña antes de guardar
		if err != nil {
			return err
		}
		s, err := r.Snapshot()
		if err != nil {
			return err
		}
		if name == "" {
			name = clean(s.Host.Name)
		}
		for _, o := range c.Servers {
			if o.URL == arg || o.Name == name {
				return fmt.Errorf("ya existe %s (%s); quítalo antes o usa otro --name", o.Name, o.URL)
			}
		}
		c.Servers = append(c.Servers, ServerConfig{name, arg, pw})
		fmt.Printf("Conexión correcta con %s (%s).\n", name, clean(s.Host.OS))
	case action == "remove" && arg != "":
		n := len(c.Servers)
		c.Servers = slices.DeleteFunc(c.Servers, func(s ServerConfig) bool { return s.Name == arg })
		if len(c.Servers) == n {
			return fmt.Errorf("no hay ningún servidor llamado %q", arg)
		}
	default:
		return errors.New(serverUsage)
	}
	if err := saveConfig(path, c); err != nil {
		return err
	}
	fmt.Println("Guardado. Aplica el cambio con:", restartHint())
	return nil
}
