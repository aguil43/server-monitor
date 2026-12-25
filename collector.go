package main

import (
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

type procPrev struct {
	cpu     float64
	created int64
}

type collector struct {
	last         time.Time
	rx, tx       uint64
	rd, wr       uint64
	procs        map[int32]procPrev
	procsAt      time.Time
	disksAt      time.Time
	topProcs     []ProcInfo
	disks        []DiskInfo
	userByPID    map[int32]string
	procInterval time.Duration
}

func newCollector() *collector {
	c := &collector{procs: map[int32]procPrev{}, userByPID: map[int32]string{}, procInterval: 5 * time.Second}
	cpu.Percent(0, false) // fija la base para la siguiente lectura
	cpu.Percent(0, true)
	c.rx, c.tx = netTotals()
	c.rd, c.wr = diskTotals()
	c.last = time.Now()
	c.readProcs()
	return c
}

func (c *collector) sample() Metrics {
	now := time.Now()
	m := Metrics{Time: now.UnixMilli()}
	if v, err := cpu.Percent(0, false); err == nil && len(v) > 0 {
		m.CPU = v[0]
	}
	m.Cores, _ = cpu.Percent(0, true)
	if v, err := mem.VirtualMemory(); err == nil {
		m.MemTotal, m.MemUsed = v.Total, v.Total-v.Available
		if v.Total > 0 {
			m.MemPct = float64(m.MemUsed) / float64(v.Total) * 100
		}
	}
	if v, err := mem.SwapMemory(); err == nil {
		m.SwapUsed, m.SwapTotal = v.Used, v.Total
	}
	if runtime.GOOS != "windows" {
		if v, err := load.Avg(); err == nil {
			m.Load = []float64{v.Load1, v.Load5, v.Load15}
		}
	}
	m.Uptime, _ = host.Uptime()

	secs := now.Sub(c.last).Seconds()
	rx, tx := netTotals()
	rd, wr := diskTotals()
	m.NetRx, m.NetTx = rate(rx, c.rx, secs), rate(tx, c.tx, secs)
	m.DiskRead, m.DiskWrite = rate(rd, c.rd, secs), rate(wr, c.wr, secs)
	c.rx, c.tx, c.rd, c.wr, c.last = rx, tx, rd, wr, now

	if now.Sub(c.disksAt) > 15*time.Second {
		c.disks, c.disksAt = readDisks(), now
	}
	if now.Sub(c.procsAt) >= c.procInterval {
		c.readProcs()
	}
	m.Disks, m.Procs = c.disks, c.topProcs
	return m
}

func rate(cur, prev uint64, secs float64) float64 {
	if cur < prev || secs <= 0 { // contador reiniciado o interfaz eliminada
		return 0
	}
	return float64(cur-prev) / secs
}

// Interfaces virtuales: su tráfico ya se cuenta en la interfaz física.
var virtualIfaces = []string{"lo", "veth", "docker", "br-", "virbr", "vnet", "tun", "tap", "wg", "tailscale", "cni", "flannel", "cali", "lxc", "lxdbr", "bonding_masters"}

func netTotals() (rx, tx uint64) {
	io, err := net.IOCounters(true)
	if err != nil {
		return
	}
next:
	for _, i := range io {
		if runtime.GOOS == "windows" {
			if strings.Contains(i.Name, "Loopback") {
				continue
			}
		} else {
			for _, p := range virtualIfaces {
				if strings.HasPrefix(i.Name, p) {
					continue next
				}
			}
		}
		rx += i.BytesRecv
		tx += i.BytesSent
	}
	return
}

func diskTotals() (rd, wr uint64) {
	io, err := disk.IOCounters()
	if err != nil {
		return
	}
	for name, d := range io {
		if runtime.GOOS == "linux" { // solo discos físicos, no particiones ni LVM
			if _, err := os.Stat("/sys/block/" + name + "/device"); err != nil {
				continue
			}
		}
		rd += d.ReadBytes
		wr += d.WriteBytes
	}
	return
}

func readDisks() []DiskInfo {
	parts, _ := disk.Partitions(false)
	seen := map[string]bool{}
	out := []DiskInfo{}
	for _, p := range parts {
		if seen[p.Device] || p.Fstype == "squashfs" || p.Fstype == "overlay" || strings.HasPrefix(p.Device, "/dev/loop") {
			continue
		}
		u, err := disk.Usage(p.Mountpoint)
		if err != nil || u.Total == 0 {
			continue
		}
		seen[p.Device] = true
		out = append(out, DiskInfo{p.Mountpoint, p.Fstype, u.Used, u.Total, u.UsedPercent})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

func (c *collector) readProcs() {
	ps, err := process.Processes()
	if err != nil {
		return
	}
	now := time.Now()
	secs := now.Sub(c.procsAt).Seconds() * float64(runtime.NumCPU())
	next := make(map[int32]procPrev, len(ps))
	users := make(map[int32]string, len(ps))
	type row struct {
		p   *process.Process
		cpu float64
		mem uint64
	}
	rows := make([]row, 0, len(ps))
	for _, p := range ps {
		if p.Pid == 0 { // "System Idle Process" en Windows
			continue
		}
		t, err := p.Times()
		if err != nil {
			continue
		}
		created, _ := p.CreateTime()
		cur := procPrev{t.User + t.System, created}
		next[p.Pid] = cur
		r := row{p: p}
		if old, ok := c.procs[p.Pid]; ok && old.created == created {
			users[p.Pid] = c.userByPID[p.Pid]
			if cur.cpu > old.cpu {
				r.cpu = (cur.cpu - old.cpu) / secs * 100
			}
		}
		if mi, err := p.MemoryInfo(); err == nil && mi != nil {
			r.mem = mi.RSS
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].cpu != rows[j].cpu {
			return rows[i].cpu > rows[j].cpu
		}
		return rows[i].mem > rows[j].mem
	})
	if len(rows) > 12 {
		rows = rows[:12]
	}
	top := make([]ProcInfo, 0, len(rows))
	for _, r := range rows {
		name, _ := r.p.Name()
		if users[r.p.Pid] == "" {
			users[r.p.Pid], _ = r.p.Username()
		}
		top = append(top, ProcInfo{r.p.Pid, procName(name), users[r.p.Pid], r.cpu, r.mem})
	}
	c.procs, c.userByPID, c.topProcs, c.procsAt = next, users, top, now
}

// procName quita los argumentos: algunos programas reescriben su nombre con toda
// la línea de comandos, que puede ser enorme o incluir secretos.
func procName(s string) string {
	s, _, _ = strings.Cut(clean(s), " -")
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40]) + "…"
	}
	return s
}

func readHost() HostInfo {
	h := HostInfo{Cores: runtime.NumCPU(), Version: version}
	if i, err := host.Info(); err == nil {
		h.Name, h.Kernel = i.Hostname, i.KernelVersion
		h.OS = strings.TrimSpace(i.Platform + " " + i.PlatformVersion)
		if i.OS == "linux" && h.OS != "" {
			h.OS = strings.ToUpper(h.OS[:1]) + h.OS[1:]
		}
	}
	if i, err := cpu.Info(); err == nil && len(i) > 0 {
		h.CPU = strings.TrimSpace(i[0].ModelName)
	}
	return h
}
