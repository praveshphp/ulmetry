// Package proc finds the top processes by CPU and by memory.
package proc

import (
	"bytes"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/praveshphp/ulmetry/internal/agent/procfs"
	pb "github.com/praveshphp/ulmetry/proto/ulmetry/v1"
)

const maxCmdline = 256

// key identifies one process instance. PIDs are reused by the kernel, so
// the start time is part of the key: same PID + same start = same process.
type key struct {
	pid   int32
	start uint64
}

// seen is what we remember about a process between rounds.
type seen struct {
	ticks   uint64 // utime + stime at the last round
	comm    string // cached so we don't allocate a new string every round
	cmdline string // read lazily, only once a process makes the top list
	uid     uint32
	hasMeta bool // cmdline + uid loaded
}

// Collector computes per-process CPU % from the change in CPU ticks between
// two rounds, then keeps the top N by CPU and the top N by RSS.
// It is not safe for concurrent use.
type Collector struct {
	fs       *procfs.FS
	topN     int
	pageSize uint64

	prev     map[key]*seen
	prevTime time.Time
	cands    []candidate // reused between rounds
}

type candidate struct {
	key     key
	st      procfs.PIDStat
	cpuPct  float64
	rssByte uint64
	info    *seen
}

// New returns a Collector that reports up to topN processes per ranking.
func New(fs *procfs.FS, topN int) *Collector {
	return &Collector{
		fs:       fs,
		topN:     topN,
		pageSize: uint64(os.Getpagesize()),
		prev:     make(map[key]*seen),
	}
}

// Collect scans /proc/<pid>/stat for every process. The first call only
// records CPU ticks (CPU % needs two readings) and returns nil.
// memTotal is the host's RAM in bytes, used for the memory percentage.
func (c *Collector) Collect(now time.Time, memTotal uint64) ([]*pb.Process, error) {
	dir, err := os.Open(c.fs.ProcRoot)
	if err != nil {
		return nil, err
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}

	elapsed := now.Sub(c.prevTime).Seconds()
	firstRound := c.prevTime.IsZero()
	next := make(map[key]*seen, len(c.prev))
	c.cands = c.cands[:0]

	for _, name := range names {
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue // not a PID directory
		}
		data, err := c.fs.Read(name + "/stat")
		if err != nil {
			continue // the process exited while we were scanning
		}
		st, comm, err := procfs.ParsePIDStat(data)
		if err != nil {
			continue
		}
		k := key{st.PID, st.StartTime}
		ticks := st.UTime + st.STime
		info, ok := c.prev[k]
		var cpu float64
		if ok && elapsed > 0 && ticks >= info.ticks {
			cpu = float64(ticks-info.ticks) / procfs.ClockTicks / elapsed * 100
		}
		if !ok {
			info = &seen{comm: string(comm)}
		}
		info.ticks = ticks
		next[k] = info
		c.cands = append(c.cands, candidate{key: k, st: st, cpuPct: cpu, rssByte: st.RSSPages * c.pageSize, info: info})
	}
	// Swapping in the new map drops processes that have exited.
	c.prev = next
	c.prevTime = now
	if firstRound {
		return nil, nil
	}
	return c.top(memTotal), nil
}

// top merges the top-N-by-CPU and top-N-by-RSS lists, without duplicates.
func (c *Collector) top(memTotal uint64) []*pb.Process {
	picked := make(map[key]bool, 2*c.topN)
	var out []*pb.Process
	pick := func() {
		for i := 0; i < len(c.cands) && i < c.topN; i++ {
			cd := &c.cands[i]
			if picked[cd.key] {
				continue
			}
			picked[cd.key] = true
			out = append(out, c.toProto(cd, memTotal))
		}
	}
	slices.SortFunc(c.cands, func(a, b candidate) int { return cmpDesc(a.cpuPct, b.cpuPct) })
	pick()
	slices.SortFunc(c.cands, func(a, b candidate) int { return cmpDesc(float64(a.rssByte), float64(b.rssByte)) })
	pick()
	return out
}

func cmpDesc(a, b float64) int {
	switch {
	case a > b:
		return -1
	case a < b:
		return 1
	}
	return 0
}

func (c *Collector) toProto(cd *candidate, memTotal uint64) *pb.Process {
	if !cd.info.hasMeta {
		// Only processes that reach the top list pay for these extra reads.
		pidDir := strconv.Itoa(int(cd.key.pid))
		cd.info.cmdline = c.readCmdline(pidDir)
		cd.info.uid = ownerUID(c.fs.ProcRoot + "/" + pidDir)
		cd.info.hasMeta = true
	}
	p := &pb.Process{
		Pid:        cd.key.pid,
		Name:       cd.info.comm,
		Uid:        cd.info.uid,
		State:      string(cd.st.State),
		CpuPercent: round2(cd.cpuPct),
		RssBytes:   cd.rssByte,
		Threads:    uint32(cd.st.NumThreads),
		Cmdline:    cd.info.cmdline,
	}
	if memTotal > 0 {
		p.MemPercent = round2(float64(cd.rssByte) / float64(memTotal) * 100)
	}
	return p
}

// readCmdline returns the process's command line with NUL separators turned
// into spaces, truncated to maxCmdline bytes. Kernel threads have none.
func (c *Collector) readCmdline(pidDir string) string {
	data, err := c.fs.Read(pidDir + "/cmdline")
	if err != nil || len(data) == 0 {
		return ""
	}
	data = bytes.TrimRight(data, "\x00")
	if len(data) > maxCmdline {
		data = data[:maxCmdline]
	}
	out := make([]byte, len(data))
	for i, b := range data {
		if b == 0 {
			b = ' '
		}
		out[i] = b
	}
	return string(out)
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
