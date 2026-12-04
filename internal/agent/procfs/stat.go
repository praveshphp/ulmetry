package procfs

import "bytes"

// CPUTimes are cumulative CPU times in USER_HZ ticks (1/100 s on Linux)
// from a "cpu" line of /proc/stat.
type CPUTimes struct {
	User, Nice, System, Idle, IOWait, IRQ, SoftIRQ, Steal uint64
}

// Total is the sum of all modes. Guest time is already counted inside User
// and Nice by the kernel, so it is deliberately not added again.
func (c CPUTimes) Total() uint64 {
	return c.User + c.Nice + c.System + c.Idle + c.IOWait + c.IRQ + c.SoftIRQ + c.Steal
}

// Stat is the subset of /proc/stat the agent uses.
type Stat struct {
	CPU          CPUTimes // aggregate of all cores
	NumCPU       int      // number of "cpuN" lines
	BootTime     int64    // Unix seconds ("btime")
	ProcsRunning uint64
	ProcsBlocked uint64
}

var (
	keyCPU          = []byte("cpu")
	keyBtime        = []byte("btime")
	keyProcsRunning = []byte("procs_running")
	keyProcsBlocked = []byte("procs_blocked")
)

// ParseStat parses /proc/stat.
func ParseStat(data []byte) (Stat, error) {
	var s Stat
	var vals [8]uint64
	seenTotal := false
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		key, rest := nextField(line)
		switch {
		case bytes.Equal(key, keyCPU):
			if _, err := parseUints(rest, vals[:]); err != nil {
				return s, err
			}
			s.CPU = CPUTimes{vals[0], vals[1], vals[2], vals[3], vals[4], vals[5], vals[6], vals[7]}
			seenTotal = true
		case bytes.HasPrefix(key, keyCPU):
			s.NumCPU++ // "cpu0", "cpu1", ...
		case bytes.Equal(key, keyBtime):
			v, err := parseUint(firstField(rest))
			if err != nil {
				return s, err
			}
			s.BootTime = int64(v)
		case bytes.Equal(key, keyProcsRunning):
			s.ProcsRunning, _ = parseUint(firstField(rest))
		case bytes.Equal(key, keyProcsBlocked):
			s.ProcsBlocked, _ = parseUint(firstField(rest))
		}
	}
	if !seenTotal {
		return s, errSyntax
	}
	return s, nil
}

func firstField(b []byte) []byte {
	f, _ := nextField(b)
	return f
}
