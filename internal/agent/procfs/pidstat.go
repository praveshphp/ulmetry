package procfs

import "bytes"

// ClockTicks is USER_HZ, the unit of CPU times in /proc. It is 100 on every
// mainstream Linux architecture (the kernel ABI fixes it), so the agent does
// not need cgo's sysconf(_SC_CLK_TCK).
const ClockTicks = 100

// PIDStat is the subset of /proc/<pid>/stat the agent uses.
type PIDStat struct {
	PID        int32
	State      byte
	UTime      uint64 // user CPU ticks
	STime      uint64 // system CPU ticks
	NumThreads uint64
	StartTime  uint64 // ticks after boot; with PID it identifies one process
	RSSPages   uint64
}

// ParsePIDStat parses /proc/<pid>/stat. It returns the command name ("comm")
// as a slice into data, so the caller decides whether to copy it.
//
// Format: "1234 (comm) S ppid pgrp ...". comm may itself contain spaces and
// ')' characters, so we take everything between the first '(' and the LAST
// ')' and parse the numeric fields after that.
func ParsePIDStat(data []byte) (PIDStat, []byte, error) {
	var s PIDStat
	open := bytes.IndexByte(data, '(')
	close := bytes.LastIndexByte(data, ')')
	if open < 0 || close < open {
		return s, nil, errSyntax
	}
	pid, err := parseUint(bytes.TrimSpace(data[:open]))
	if err != nil {
		return s, nil, err
	}
	s.PID = int32(pid)
	comm := data[open+1 : close]

	rest := data[close+1:]
	state, rest := nextField(rest)
	if len(state) != 1 {
		return s, nil, errSyntax
	}
	s.State = state[0]

	// Fields after state, numbered from 0: ppid(0) pgrp(1) session(2)
	// tty_nr(3) tpgid(4) flags(5) minflt(6) cminflt(7) majflt(8) cmajflt(9)
	// utime(10) stime(11) cutime(12) cstime(13) priority(14) nice(15)
	// num_threads(16) itrealvalue(17) starttime(18) vsize(19) rss(20).
	// tty_nr and friends can be negative, so read them as raw fields.
	var v [21]uint64
	for i := range v {
		var f []byte
		f, rest = nextField(rest)
		if len(f) == 0 {
			return s, nil, errSyntax
		}
		switch i {
		case 10, 11, 16, 18, 20:
			n, err := parseUint(f)
			if err != nil {
				return s, nil, err
			}
			v[i] = n
		}
	}
	s.UTime, s.STime = v[10], v[11]
	s.NumThreads = v[16]
	s.StartTime = v[18]
	s.RSSPages = v[20]
	return s, comm, nil
}
