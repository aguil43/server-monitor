package main

import (
	"context"
	"strings"
	"unicode"
)

// Metrics es una muestra completa del estado del servidor.
type Metrics struct {
	Time      int64      `json:"time"` // ms desde epoch
	CPU       float64    `json:"cpu"`
	Cores     []float64  `json:"cores"`
	Load      []float64  `json:"load,omitempty"` // solo Linux
	MemUsed   uint64     `json:"mem_used"`
	MemTotal  uint64     `json:"mem_total"`
	MemPct    float64    `json:"mem_pct"`
	SwapUsed  uint64     `json:"swap_used"`
	SwapTotal uint64     `json:"swap_total"`
	NetRx     float64    `json:"net_rx"` // bytes/s
	NetTx     float64    `json:"net_tx"`
	DiskRead  float64    `json:"disk_read"`
	DiskWrite float64    `json:"disk_write"`
	Uptime    uint64     `json:"uptime"`
	Disks     []DiskInfo `json:"disks"`
	Procs     []ProcInfo `json:"procs"`
}

type DiskInfo struct {
	Mount string  `json:"mount"`
	FS    string  `json:"fs"`
	Used  uint64  `json:"used"`
	Total uint64  `json:"total"`
	Pct   float64 `json:"pct"`
}

type ProcInfo struct {
	PID  int32   `json:"pid"`
	Name string  `json:"name"`
	User string  `json:"user"`
	CPU  float64 `json:"cpu"` // % de la capacidad total del equipo
	Mem  uint64  `json:"mem"`
}

// Point es la versión compacta de Metrics para las gráficas.
type Point struct {
	T     int64   `json:"t"`
	CPU   float64 `json:"cpu"`
	Mem   float64 `json:"mem"`
	Rx    float64 `json:"rx"`
	Tx    float64 `json:"tx"`
	Read  float64 `json:"rd"`
	Write float64 `json:"wr"`
}

type HostInfo struct {
	Name    string `json:"name"`
	OS      string `json:"os"`
	Kernel  string `json:"kernel"`
	CPU     string `json:"cpu"`
	Cores   int    `json:"cores"`
	Version string `json:"version"`
}

type Session struct {
	User  string `json:"user"`
	From  string `json:"from"`
	TTY   string `json:"tty"`
	Since int64  `json:"since,omitempty"`
	State string `json:"state,omitempty"`
}

type ServiceStatus struct {
	Name  string `json:"name"`
	Up    bool   `json:"up"`
	State string `json:"state"`
}

const (
	KindAccess = "access"
	KindSystem = "system"

	ActLogin     = "login"
	ActFailure   = "failure"
	ActLogout    = "logout"
	ActPrivilege = "privilege"
	ActAccount   = "account"
)

type Access struct {
	Service string `json:"service"` // SSH, RDP, sudo...
	Action  string `json:"action"`
	User    string `json:"user"`
	IP      string `json:"ip"`
	Method  string `json:"method,omitempty"`
}

type LogEntry struct {
	ID      int64   `json:"id"`
	Time    int64   `json:"time"`
	Level   string  `json:"level"` // info, warning, error, critical
	Kind    string  `json:"kind"`
	Source  string  `json:"source"`
	Message string  `json:"message"`
	Access  *Access `json:"access,omitempty"`
}

type IPCount struct {
	IP    string `json:"ip"`
	Count int    `json:"count"`
	User  string `json:"user"`
	Last  int64  `json:"last"`
}

type AccessSummary struct {
	Success  int       `json:"success"`
	Failures int       `json:"failures"`
	TopIPs   []IPCount `json:"top_ips"`
}

type Alert struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Level   string `json:"level"` // info, warning, critical
	Title   string `json:"title"`
	Message string `json:"message"`
	Start   int64  `json:"start"`
	End     int64  `json:"end,omitempty"`
	State   string `json:"state"` // active, resolved, event
}

type Snapshot struct {
	Host     HostInfo        `json:"host"`
	Metrics  Metrics         `json:"metrics"`
	Sessions []Session       `json:"sessions"`
	Access   AccessSummary   `json:"access"`
	Services []ServiceStatus `json:"services"`
	Phones   []PhoneStatus   `json:"phones"`
	Warnings []string        `json:"warnings"`
}

// Event es lo que se difunde en tiempo real (solo un campo está presente).
type Event struct {
	Snapshot *Snapshot
	Log      *LogEntry
	Alert    *Alert
}

// Source abstrae de dónde salen los datos: este equipo o un srvmon remoto.
type Source interface {
	Snapshot() (Snapshot, error)
	History(rng string) ([]Point, error)
	Logs(kind string, limit int) ([]LogEntry, error)
	Alerts() ([]Alert, error)
	Subscribe(ctx context.Context) <-chan Event
}

// clean elimina caracteres de control: los nombres de usuario y mensajes de un
// log los puede elegir un atacante, y podrían inyectar secuencias de terminal.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 2000 {
		s = string(r[:2000]) + "…"
	}
	return s
}
