package host

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/procfs"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

// fakeHost writes a minimal /proc + /sys tree into a temp dir.
type fakeHost struct {
	t    *testing.T
	proc string
	sys  string
}

func newFakeHost(t *testing.T) *fakeHost {
	dir := t.TempDir()
	h := &fakeHost{t: t, proc: filepath.Join(dir, "proc"), sys: filepath.Join(dir, "sys")}
	for _, d := range []string{h.proc + "/net", h.proc + "/self", h.sys + "/block/sda"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.write("meminfo", "MemTotal: 1000 kB\nMemFree: 200 kB\nMemAvailable: 600 kB\nBuffers: 10 kB\nCached: 100 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	h.write("loadavg", "1.50 1.00 0.50 2/300 999\n")
	h.write("uptime", "100.00 300.00\n")
	h.write("self/mounts", "/dev/sda1 / ext4 rw 0 0\ntmpfs /run tmpfs rw 0 0\n")
	return h
}

func (h *fakeHost) write(name, content string) {
	if err := os.WriteFile(filepath.Join(h.proc, name), []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// round writes cumulative counters for one collection round.
func (h *fakeHost) round(cpuUser, cpuIdle, sectorsRead, rxBytes uint64) {
	h.write("stat", "cpu  "+itoa(cpuUser)+" 0 0 "+itoa(cpuIdle)+" 0 0 0 0 0 0\ncpu0 1 0 0 1 0 0 0 0 0 0\nbtime 1700000000\nprocs_blocked 0\n")
	h.write("diskstats", "   8 0 sda 10 0 "+itoa(sectorsRead)+" 0 0 0 0 0 0 0 0\n   8 1 sda1 10 0 5 0 0 0 0 0 0 0 0\n   7 0 loop0 1 0 1 0 0 0 0 0 0 0 0\n")
	h.write("net/dev", "h\nh\n    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n  eth0: "+itoa(rxBytes)+" 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n")
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func find(samples []*pb.Sample, name string, kv ...string) (float64, bool) {
next:
	for _, s := range samples {
		if s.Name != name {
			continue
		}
		for i := 0; i+1 < len(kv); i += 2 {
			found := false
			for _, l := range s.Labels {
				if l.Name == kv[i] && l.Value == kv[i+1] {
					found = true
				}
			}
			if !found {
				continue next
			}
		}
		return s.Value, true
	}
	return 0, false
}

func TestCollectorRates(t *testing.T) {
	h := newFakeHost(t)
	c := New(procfs.NewFS(h.proc, h.sys), nil)
	c.fsUsage = func(string) (usage, error) {
		return usage{Size: 1000, Used: 250, Avail: 750, Inodes: 100, InodesFree: 90}, nil
	}

	t0 := time.Unix(1700000000, 0)
	h.round(100, 900, 1000, 5000)
	first := c.Collect(t0)

	// Round 1 has gauges but no rates yet.
	if _, ok := find(first, "system_cpu_usage_percent"); ok {
		t.Error("CPU usage reported before a previous reading existed")
	}
	if v, ok := find(first, "system_memory_used_percent"); !ok || v != 40 {
		t.Errorf("memory used %% = %v (ok=%v), want 40", v, ok)
	}
	if v, ok := find(first, "system_filesystem_used_percent", "mountpoint", "/"); !ok || v != 25 {
		t.Errorf("fs used %% = %v (ok=%v), want 25", v, ok)
	}
	if _, ok := find(first, "system_filesystem_size_bytes", "mountpoint", "/run"); ok {
		t.Error("tmpfs must be skipped")
	}

	// Round 2, 10 s later: 30 user ticks + 70 idle ticks → 30% busy.
	// 2000 more sectors in 10 s → 200 sectors/s → 102400 bytes/s.
	h.round(130, 970, 3000, 15000)
	second := c.Collect(t0.Add(10 * time.Second))

	checks := []struct {
		name string
		kv   []string
		want float64
	}{
		{"system_cpu_usage_percent", nil, 30},
		{"system_cpu_percent", []string{"mode", "user"}, 30},
		{"system_cpu_percent", []string{"mode", "idle"}, 70},
		{"system_disk_read_bytes_per_second", []string{"device", "sda"}, 102400},
		{"system_network_receive_bytes_per_second", []string{"interface", "eth0"}, 1000},
		{"system_load1", nil, 1.5},
		{"system_uptime_seconds", nil, 100},
	}
	for _, ck := range checks {
		got, ok := find(second, ck.name, ck.kv...)
		if !ok || math.Abs(got-ck.want) > 1e-9 {
			t.Errorf("%s%v = %v (ok=%v), want %v", ck.name, ck.kv, got, ok, ck.want)
		}
	}
	// Partitions, loop devices and lo must not appear.
	if _, ok := find(second, "system_disk_read_bytes_per_second", "device", "sda1"); ok {
		t.Error("partition sda1 reported")
	}
	if _, ok := find(second, "system_network_receive_bytes_per_second", "interface", "lo"); ok {
		t.Error("loopback reported")
	}
}

func TestCollectorCounterReset(t *testing.T) {
	h := newFakeHost(t)
	c := New(procfs.NewFS(h.proc, h.sys), nil)
	c.fsUsage = func(string) (usage, error) { return usage{}, nil }
	t0 := time.Unix(1700000000, 0)
	h.round(100, 900, 5000, 5000)
	c.Collect(t0)
	h.round(110, 990, 100, 10) // disk + net counters went backwards (reboot)
	s := c.Collect(t0.Add(10 * time.Second))
	if v, _ := find(s, "system_disk_read_bytes_per_second", "device", "sda"); v != 0 {
		t.Errorf("disk rate after reset = %v, want 0", v)
	}
	if v, _ := find(s, "system_network_receive_bytes_per_second", "interface", "eth0"); v != 0 {
		t.Errorf("net rate after reset = %v, want 0", v)
	}
}

func TestCollectorMissingFiles(t *testing.T) {
	// An empty /proc must not panic; it just yields no samples.
	dir := t.TempDir()
	c := New(procfs.NewFS(dir, dir), nil)
	if s := c.Collect(time.Now()); len(s) != 0 {
		t.Errorf("got %d samples from empty proc", len(s))
	}
}
