package procfs

import "bytes"

// MemInfo holds /proc/meminfo values, converted to bytes.
type MemInfo struct {
	Total, Free, Available, Buffers, Cached, SReclaimable uint64
	SwapTotal, SwapFree                                   uint64
}

// Used is memory in use by applications: total minus what could be
// reclaimed without swapping. This matches the "used" column of `free`.
func (m MemInfo) Used() uint64 {
	if m.Available > m.Total {
		return 0
	}
	return m.Total - m.Available
}

// ParseMeminfo parses /proc/meminfo. Lines look like
// "MemTotal:       16318096 kB".
func ParseMeminfo(data []byte) (MemInfo, error) {
	var m MemInfo
	haveAvailable := false
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		key := line[:colon]
		num, rest := nextField(line[colon+1:])
		v, err := parseUint(num)
		if err != nil {
			continue // a value we can't read is skipped, not fatal
		}
		if unit := firstField(rest); len(unit) == 2 && unit[0] == 'k' {
			v *= 1024 // "kB"
		}
		// A switch on string(key) does not allocate: the compiler
		// recognises the conversion is only used for comparison.
		switch string(key) {
		case "MemTotal":
			m.Total = v
		case "MemFree":
			m.Free = v
		case "MemAvailable":
			m.Available = v
			haveAvailable = true
		case "Buffers":
			m.Buffers = v
		case "Cached":
			m.Cached = v
		case "SReclaimable":
			m.SReclaimable = v
		case "SwapTotal":
			m.SwapTotal = v
		case "SwapFree":
			m.SwapFree = v
		}
	}
	if m.Total == 0 {
		return m, errSyntax
	}
	if !haveAvailable {
		// Kernels before 3.14 have no MemAvailable; estimate it.
		m.Available = m.Free + m.Buffers + m.Cached + m.SReclaimable
	}
	return m, nil
}
