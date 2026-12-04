package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/procfs"
)

func writeProc(t *testing.T, root string, pid int, comm string, ticks, start, rssPages uint64, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprint(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 %d 0 0 0 20 0 3 0 %d 1000 %d 0", pid, comm, ticks, start, rssPages)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTopProcesses(t *testing.T) {
	root := t.TempDir()
	c := New(procfs.NewFS(root, root), 2)
	page := c.pageSize

	writeProc(t, root, 10, "php-fpm", 100, 5, 100, "php-fpm: pool www\x00")
	writeProc(t, root, 20, "mysqld", 100, 6, 10000, "/usr/sbin/mysqld\x00--user=mysql\x00")
	writeProc(t, root, 30, "idle", 100, 7, 1, "")
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil { // non-PID dir is ignored
		t.Fatal(err)
	}

	t0 := time.Unix(1000, 0)
	if got, err := c.Collect(t0, 0); err != nil || got != nil {
		t.Fatalf("first round = %v, %v; want nil (priming)", got, err)
	}

	// 10 s later: php-fpm used 50 ticks (0.5 s → 5%), mysqld 10 ticks (1%).
	writeProc(t, root, 10, "php-fpm", 150, 5, 100, "php-fpm: pool www\x00")
	writeProc(t, root, 20, "mysqld", 110, 6, 10000, "/usr/sbin/mysqld\x00--user=mysql\x00")
	got, err := c.Collect(t0.Add(10*time.Second), 100000*page)
	if err != nil {
		t.Fatal(err)
	}
	// top-2 CPU = php-fpm, mysqld; top-2 RSS = mysqld, php-fpm → 2 unique.
	if len(got) != 2 {
		t.Fatalf("got %d processes: %+v", len(got), got)
	}
	if got[0].Name != "php-fpm" || got[0].CpuPercent != 5 {
		t.Errorf("first = %+v, want php-fpm at 5%%", got[0])
	}
	if got[1].Name != "mysqld" || got[1].CpuPercent != 1 || got[1].MemPercent != 10 {
		t.Errorf("second = %+v, want mysqld at 1%% CPU, 10%% mem", got[1])
	}
	if got[1].Cmdline != "/usr/sbin/mysqld --user=mysql" {
		t.Errorf("cmdline = %q", got[1].Cmdline)
	}
}

func TestPIDReuseIsNewProcess(t *testing.T) {
	root := t.TempDir()
	c := New(procfs.NewFS(root, root), 5)
	writeProc(t, root, 10, "old", 1000, 5, 1, "")
	t0 := time.Unix(1000, 0)
	c.Collect(t0, 0)
	// Same PID, new start time, fewer ticks: a different process. Its CPU
	// must not be computed against the old process's tick count.
	writeProc(t, root, 10, "new", 10, 900, 1, "")
	got, _ := c.Collect(t0.Add(10*time.Second), 0)
	if len(got) != 1 || got[0].Name != "new" || got[0].CpuPercent != 0 {
		t.Errorf("got %+v", got)
	}
}
