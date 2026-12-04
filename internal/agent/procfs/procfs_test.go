package procfs

import (
	"os"
	"path/filepath"
	"testing"
)

// fixture loads a file captured from a real WSL2 Ubuntu host (testdata/wsl).
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "wsl", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseStat(t *testing.T) {
	s, err := ParseStat(fixture(t, "stat"))
	if err != nil {
		t.Fatal(err)
	}
	want := CPUTimes{User: 150, Nice: 0, System: 270, Idle: 7929, IOWait: 110, IRQ: 0, SoftIRQ: 54, Steal: 0}
	if s.CPU != want {
		t.Errorf("CPU = %+v, want %+v", s.CPU, want)
	}
	if s.NumCPU != 32 || s.BootTime != 1796405553 || s.ProcsRunning != 1 || s.ProcsBlocked != 0 {
		t.Errorf("got NumCPU=%d BootTime=%d running=%d blocked=%d", s.NumCPU, s.BootTime, s.ProcsRunning, s.ProcsBlocked)
	}
	if s.CPU.Total() != 150+270+7929+110+54 {
		t.Errorf("Total = %d", s.CPU.Total())
	}
}

func TestParseStatRejectsGarbage(t *testing.T) {
	if _, err := ParseStat([]byte("hello world\n")); err == nil {
		t.Fatal("expected error for file without a cpu line")
	}
	if _, err := ParseStat([]byte("cpu 1 2 x 4\n")); err == nil {
		t.Fatal("expected error for non-numeric field")
	}
}

func TestParseMeminfo(t *testing.T) {
	m, err := ParseMeminfo(fixture(t, "meminfo"))
	if err != nil {
		t.Fatal(err)
	}
	const k = 1024
	want := MemInfo{
		Total: 16225456 * k, Free: 14198592 * k, Available: 15352700 * k,
		Buffers: 50596 * k, Cached: 1280504 * k, SReclaimable: 28176 * k,
		SwapTotal: 4194304 * k, SwapFree: 4194304 * k,
	}
	if m != want {
		t.Errorf("got %+v\nwant %+v", m, want)
	}
	if m.Used() != (16225456-15352700)*k {
		t.Errorf("Used = %d", m.Used())
	}
}

func TestParseMeminfoOldKernel(t *testing.T) {
	// No MemAvailable line: it must be estimated from free + caches.
	data := []byte("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\nSReclaimable: 25 kB\n")
	m, err := ParseMeminfo(data)
	if err != nil {
		t.Fatal(err)
	}
	if m.Available != 375*1024 {
		t.Errorf("Available = %d, want %d", m.Available, 375*1024)
	}
}

func TestParseLoadavgAndUptime(t *testing.T) {
	l, err := ParseLoadavg([]byte("0.52 1.05 12.50 3/1234 56789\n"))
	if err != nil {
		t.Fatal(err)
	}
	if l.Load1 != 0.52 || l.Load5 != 1.05 || l.Load15 != 12.5 || l.Running != 3 || l.Total != 1234 {
		t.Errorf("got %+v", l)
	}
	if _, err := ParseLoadavg(fixture(t, "loadavg")); err != nil {
		t.Errorf("fixture: %v", err)
	}
	up, err := ParseUptime(fixture(t, "uptime"))
	if err != nil || up != 2.72 {
		t.Errorf("uptime = %v, %v", up, err)
	}
}

func TestParseDiskstats(t *testing.T) {
	keep := func(name []byte) bool { return !IsVirtualDisk(name) }
	disks, err := ParseDiskstats(fixture(t, "diskstats"), keep, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 4 {
		t.Fatalf("got %d disks (%+v), want sda..sdd only", len(disks), disks)
	}
	var sdd DiskStat
	for _, d := range disks {
		if d.Name == "sdd" {
			sdd = d
		}
	}
	want := DiskStat{Name: "sdd", Reads: 3307, SectorsRead: 1161842, Writes: 52, SectorsWritten: 10384, IOTicksMs: 720}
	if sdd != want {
		t.Errorf("sdd = %+v, want %+v", sdd, want)
	}
}

func TestParseNetDev(t *testing.T) {
	keep := func(name []byte) bool { return !IsVirtualIface(name) }
	ifaces, err := ParseNetDev(fixture(t, "net_dev"), keep, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := NetStat{Iface: "eth0", RxBytes: 132, RxPackets: 2, TxBytes: 648, TxPackets: 8}
	if len(ifaces) != 1 || ifaces[0] != want {
		t.Errorf("got %+v, want [%+v]", ifaces, want)
	}

	// Old-kernel format where a large counter touches the colon.
	old := []byte("h1\nh2\n  eth1:4294967296 10 1 2 0 0 0 0 99 5 3 4 0 0 0 0\n")
	ifaces, err = ParseNetDev(old, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = NetStat{Iface: "eth1", RxBytes: 4294967296, RxPackets: 10, RxErrors: 3, TxBytes: 99, TxPackets: 5, TxErrors: 7}
	if len(ifaces) != 1 || ifaces[0] != want {
		t.Errorf("got %+v, want [%+v]", ifaces, want)
	}
}

func TestParseMounts(t *testing.T) {
	mounts, err := ParseMounts(fixture(t, "mounts"))
	if err != nil {
		t.Fatal(err)
	}
	// From the WSL fixture: /dev/sdb (ro headers) and /dev/sdd at "/".
	// /dev/sdd is also mounted at /mnt/wslg/distro; that duplicate must go.
	// 9p (/mnt/c), overlay, tmpfs etc. must be skipped.
	want := map[string]string{"/dev/sdb": "/usr/src/linux-headers-6.18.58.1-microsoft-standard-WSL2", "/dev/sdd": "/"}
	if len(mounts) != len(want) {
		t.Fatalf("got %+v", mounts)
	}
	for _, m := range mounts {
		if want[m.Device] != m.MountPoint || m.FSType != "ext4" {
			t.Errorf("unexpected mount %+v", m)
		}
	}
}

func TestUnescapeOctal(t *testing.T) {
	cases := map[string]string{
		`/mnt/my\040disk`: "/mnt/my disk",
		`C:\134`:          `C:\`,
		`plain`:           "plain",
		`trail\04`:        `trail\04`, // too short to be an escape
	}
	for in, want := range cases {
		if got := unescapeOctal([]byte(in)); got != want {
			t.Errorf("unescapeOctal(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePIDStat(t *testing.T) {
	s, comm, err := ParsePIDStat(fixture(t, "pid_stat"))
	if err != nil {
		t.Fatal(err)
	}
	want := PIDStat{PID: 1, State: 'S', UTime: 7, STime: 14, NumThreads: 1, StartTime: 76, RSSPages: 3068}
	if s != want || string(comm) != "systemd" {
		t.Errorf("got %+v comm=%q, want %+v", s, comm, want)
	}

	// comm containing spaces and a ')' must not shift the fields.
	tricky := []byte("42 (my (weird) proc) R 1 42 42 0 -1 0 0 0 0 0 500 250 0 0 20 0 4 0 1000 1234 77 0 0")
	s, comm, err = ParsePIDStat(tricky)
	if err != nil {
		t.Fatal(err)
	}
	if string(comm) != "my (weird) proc" || s.UTime != 500 || s.STime != 250 || s.NumThreads != 4 || s.StartTime != 1000 || s.RSSPages != 77 {
		t.Errorf("got %+v comm=%q", s, comm)
	}
}

func TestParseUintOverflow(t *testing.T) {
	if _, err := parseUint([]byte("18446744073709551615")); err != nil {
		t.Errorf("max uint64 rejected: %v", err)
	}
	if _, err := parseUint([]byte("18446744073709551616")); err == nil {
		t.Error("overflow not detected")
	}
}

// Benchmarks: run with `make bench`. The parsers should report 0 allocs/op
// (diskstats/netdev allocate only the device-name strings).

func BenchmarkParseStat(b *testing.B) {
	data := fixture(b, "stat")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParseStat(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseMeminfo(b *testing.B) {
	data := fixture(b, "meminfo")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParseMeminfo(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseDiskstats(b *testing.B) {
	data := fixture(b, "diskstats")
	keep := func(name []byte) bool { return !IsVirtualDisk(name) }
	out := make([]DiskStat, 0, 16)
	b.ReportAllocs()
	for b.Loop() {
		var err error
		if out, err = ParseDiskstats(data, keep, out[:0]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParsePIDStat(b *testing.B) {
	data := fixture(b, "pid_stat")
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := ParsePIDStat(data); err != nil {
			b.Fatal(err)
		}
	}
}
