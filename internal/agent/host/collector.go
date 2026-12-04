// Package host collects host-level metrics (CPU, memory, load, disks,
// network, filesystems) from /proc and turns them into samples.
package host

import (
	"log/slog"
	"strings"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/procfs"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// usage is filesystem space as reported by statfs.
type usage struct {
	Size, Used, Avail, Inodes, InodesFree uint64
}

// Collector turns /proc counters into samples. Most kernel counters are
// cumulative ("bytes read since boot"), so the collector keeps the previous
// reading and reports the per-second rate between two rounds. The first
// call to Collect therefore only primes that state for rate metrics.
//
// A Collector is not safe for concurrent use.
type Collector struct {
	fs  *procfs.FS
	log *slog.Logger

	// fsUsage is a field so tests can fake statfs.
	fsUsage func(path string) (usage, error)

	havePrev bool
	prevTime time.Time
	prevCPU  procfs.CPUTimes
	prevDisk map[string]procfs.DiskStat
	prevNet  map[string]procfs.NetStat

	// Reused between rounds to avoid allocating new slices every time.
	disks []procfs.DiskStat
	nets  []procfs.NetStat

	// Last values, exposed for HostInfo.
	lastStat procfs.Stat
	lastMem  procfs.MemInfo
}

// New returns a Collector reading through fs.
func New(fs *procfs.FS, log *slog.Logger) *Collector {
	return &Collector{
		fs:       fs,
		log:      log,
		fsUsage:  fsUsage,
		prevDisk: make(map[string]procfs.DiskStat),
		prevNet:  make(map[string]procfs.NetStat),
	}
}

// Collect reads /proc once and returns the samples for this round.
// A missing or unreadable file is logged and skipped; the remaining metrics
// are still returned, so one odd file never blanks a host's dashboard.
func (c *Collector) Collect(now time.Time) []*pb.Sample {
	var b builder
	elapsed := now.Sub(c.prevTime).Seconds()
	rates := c.havePrev && elapsed > 0

	c.collectCPU(&b, rates)
	c.collectMemory(&b)
	c.collectLoad(&b)
	c.collectDisks(&b, rates, elapsed)
	c.collectNetwork(&b, rates, elapsed)
	c.collectFilesystems(&b)
	c.collectUptime(&b)

	c.havePrev = true
	c.prevTime = now
	return b.samples
}

// LastStat returns the most recent /proc/stat reading (boot time, CPU count).
func (c *Collector) LastStat() procfs.Stat { return c.lastStat }

// LastMem returns the most recent /proc/meminfo reading.
func (c *Collector) LastMem() procfs.MemInfo { return c.lastMem }

func (c *Collector) collectCPU(b *builder, rates bool) {
	data, err := c.fs.Read("stat")
	if err != nil {
		c.warn("stat", err)
		return
	}
	st, err := procfs.ParseStat(data)
	if err != nil {
		c.warn("stat", err)
		return
	}
	c.lastStat = st
	b.add("system_processes_blocked", float64(st.ProcsBlocked))

	prev := c.prevCPU
	c.prevCPU = st.CPU
	if !rates {
		return
	}
	total := float64(delta(st.CPU.Total(), prev.Total()))
	if total == 0 {
		return
	}
	pct := func(cur, old uint64) float64 { return float64(delta(cur, old)) / total * 100 }
	idle := pct(st.CPU.Idle, prev.Idle)
	iowait := pct(st.CPU.IOWait, prev.IOWait)
	b.add("system_cpu_usage_percent", clampPct(100-idle-iowait))
	b.add("system_cpu_percent", pct(st.CPU.User, prev.User), "mode", "user")
	b.add("system_cpu_percent", pct(st.CPU.Nice, prev.Nice), "mode", "nice")
	b.add("system_cpu_percent", pct(st.CPU.System, prev.System), "mode", "system")
	b.add("system_cpu_percent", idle, "mode", "idle")
	b.add("system_cpu_percent", iowait, "mode", "iowait")
	b.add("system_cpu_percent", pct(st.CPU.IRQ, prev.IRQ), "mode", "irq")
	b.add("system_cpu_percent", pct(st.CPU.SoftIRQ, prev.SoftIRQ), "mode", "softirq")
	b.add("system_cpu_percent", pct(st.CPU.Steal, prev.Steal), "mode", "steal")
}

func (c *Collector) collectMemory(b *builder) {
	data, err := c.fs.Read("meminfo")
	if err != nil {
		c.warn("meminfo", err)
		return
	}
	m, err := procfs.ParseMeminfo(data)
	if err != nil {
		c.warn("meminfo", err)
		return
	}
	c.lastMem = m
	b.add("system_memory_total_bytes", float64(m.Total))
	b.add("system_memory_available_bytes", float64(m.Available))
	b.add("system_memory_used_bytes", float64(m.Used()))
	b.add("system_memory_used_percent", float64(m.Used())/float64(m.Total)*100)
	b.add("system_memory_cached_bytes", float64(m.Cached+m.SReclaimable))
	b.add("system_memory_buffers_bytes", float64(m.Buffers))
	b.add("system_swap_total_bytes", float64(m.SwapTotal))
	swapUsed := m.SwapTotal - min(m.SwapFree, m.SwapTotal)
	b.add("system_swap_used_bytes", float64(swapUsed))
	if m.SwapTotal > 0 {
		b.add("system_swap_used_percent", float64(swapUsed)/float64(m.SwapTotal)*100)
	}
}

func (c *Collector) collectLoad(b *builder) {
	data, err := c.fs.Read("loadavg")
	if err != nil {
		c.warn("loadavg", err)
		return
	}
	l, err := procfs.ParseLoadavg(data)
	if err != nil {
		c.warn("loadavg", err)
		return
	}
	b.add("system_load1", l.Load1)
	b.add("system_load5", l.Load5)
	b.add("system_load15", l.Load15)
	b.add("system_processes_running", float64(l.Running))
	b.add("system_processes_total", float64(l.Total))
}

func (c *Collector) collectDisks(b *builder, rates bool, elapsed float64) {
	data, err := c.fs.Read("diskstats")
	if err != nil {
		c.warn("diskstats", err)
		return
	}
	c.disks, err = procfs.ParseDiskstats(data, c.isWholeDisk, c.disks[:0])
	if err != nil {
		c.warn("diskstats", err)
		return
	}
	for _, d := range c.disks {
		prev, ok := c.prevDisk[d.Name]
		c.prevDisk[d.Name] = d
		if !rates || !ok {
			continue
		}
		b.add("system_disk_read_bytes_per_second", perSec(d.SectorsRead, prev.SectorsRead, elapsed)*procfs.SectorSize, "device", d.Name)
		b.add("system_disk_write_bytes_per_second", perSec(d.SectorsWritten, prev.SectorsWritten, elapsed)*procfs.SectorSize, "device", d.Name)
		b.add("system_disk_reads_per_second", perSec(d.Reads, prev.Reads, elapsed), "device", d.Name)
		b.add("system_disk_writes_per_second", perSec(d.Writes, prev.Writes, elapsed), "device", d.Name)
		// io_ticks is ms the device was busy; per second of wall time → %.
		b.add("system_disk_busy_percent", clampPct(perSec(d.IOTicksMs, prev.IOTicksMs, elapsed)/10), "device", d.Name)
	}
}

// isWholeDisk keeps real whole disks: /sys/block lists whole devices only
// (no partitions), and loop/ram devices are dropped.
func (c *Collector) isWholeDisk(name []byte) bool {
	if procfs.IsVirtualDisk(name) {
		return false
	}
	return c.fs.SysExists("block/" + string(name))
}

func (c *Collector) collectNetwork(b *builder, rates bool, elapsed float64) {
	data, err := c.fs.Read("net/dev")
	if err != nil {
		c.warn("net/dev", err)
		return
	}
	keep := func(name []byte) bool { return !procfs.IsVirtualIface(name) }
	c.nets, err = procfs.ParseNetDev(data, keep, c.nets[:0])
	if err != nil {
		c.warn("net/dev", err)
		return
	}
	for _, n := range c.nets {
		prev, ok := c.prevNet[n.Iface]
		c.prevNet[n.Iface] = n
		if !rates || !ok {
			continue
		}
		b.add("system_network_receive_bytes_per_second", perSec(n.RxBytes, prev.RxBytes, elapsed), "interface", n.Iface)
		b.add("system_network_transmit_bytes_per_second", perSec(n.TxBytes, prev.TxBytes, elapsed), "interface", n.Iface)
		b.add("system_network_receive_packets_per_second", perSec(n.RxPackets, prev.RxPackets, elapsed), "interface", n.Iface)
		b.add("system_network_transmit_packets_per_second", perSec(n.TxPackets, prev.TxPackets, elapsed), "interface", n.Iface)
		b.add("system_network_receive_errors_per_second", perSec(n.RxErrors, prev.RxErrors, elapsed), "interface", n.Iface)
		b.add("system_network_transmit_errors_per_second", perSec(n.TxErrors, prev.TxErrors, elapsed), "interface", n.Iface)
	}
}

func (c *Collector) collectFilesystems(b *builder) {
	data, err := c.fs.Read("self/mounts")
	if err != nil {
		c.warn("mounts", err)
		return
	}
	mounts, err := procfs.ParseMounts(data)
	if err != nil {
		c.warn("mounts", err)
		return
	}
	for _, m := range mounts {
		// Statfs the mount point as seen from the agent. When /proc belongs
		// to the host but the agent runs in a container, the host root must
		// be mounted at the same paths (handled in a later milestone).
		u, err := c.fsUsage(m.MountPoint)
		if err != nil || u.Size == 0 {
			continue
		}
		labels := []string{"mountpoint", m.MountPoint, "device", m.Device, "fstype", m.FSType}
		b.add("system_filesystem_size_bytes", float64(u.Size), labels...)
		b.add("system_filesystem_used_bytes", float64(u.Used), labels...)
		b.add("system_filesystem_free_bytes", float64(u.Avail), labels...)
		if u.Used+u.Avail > 0 {
			// df's formula: used / (used + available to users).
			b.add("system_filesystem_used_percent", float64(u.Used)/float64(u.Used+u.Avail)*100, labels...)
		}
		if u.Inodes > 0 {
			b.add("system_filesystem_inodes_used_percent", float64(u.Inodes-u.InodesFree)/float64(u.Inodes)*100, labels...)
		}
	}
}

func (c *Collector) collectUptime(b *builder) {
	data, err := c.fs.Read("uptime")
	if err != nil {
		c.warn("uptime", err)
		return
	}
	if up, err := procfs.ParseUptime(data); err == nil {
		b.add("system_uptime_seconds", up)
	}
}

func (c *Collector) warn(file string, err error) {
	if c.log != nil {
		c.log.Warn("collect failed", "file", file, "err", err)
	}
}

// delta returns cur-prev for a cumulative counter. If the counter went
// backwards (wrapped or reset by a reboot) it returns 0 instead of a huge
// bogus value.
func delta(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

func perSec(cur, prev uint64, elapsed float64) float64 {
	return float64(delta(cur, prev)) / elapsed
}

func clampPct(v float64) float64 { return max(0, min(100, v)) }

// builder accumulates samples for one round.
type builder struct {
	samples []*pb.Sample
}

// add appends one sample. kv holds label pairs: "device", "sda", ...
func (b *builder) add(name string, value float64, kv ...string) {
	s := &pb.Sample{Name: name, Value: value}
	if len(kv) > 0 {
		s.Labels = make([]*pb.Label, 0, len(kv)/2)
		for i := 0; i+1 < len(kv); i += 2 {
			s.Labels = append(s.Labels, &pb.Label{Name: kv[i], Value: kv[i+1]})
		}
	}
	b.samples = append(b.samples, s)
}

// MachineID returns the stable host identity from /etc/machine-id (or the
// D-Bus copy). procRoot is used to find the host's /etc when the agent runs
// in a container with the host filesystem mounted (e.g. /host/proc →
// /host/etc).
func MachineID(fs *procfs.FS) string {
	etc := strings.TrimSuffix(fs.ProcRoot, "proc") + "etc/machine-id"
	for _, p := range []string{etc, "/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := readSmall(p); err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}

// KernelRelease returns /proc/sys/kernel/osrelease, e.g. "6.8.0-45-generic".
func KernelRelease(fs *procfs.FS) string {
	b, err := fs.Read("sys/kernel/osrelease")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
