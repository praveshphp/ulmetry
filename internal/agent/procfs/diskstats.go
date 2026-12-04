package procfs

import "bytes"

// SectorSize is the unit of the sector columns in /proc/diskstats. The kernel
// always reports 512-byte sectors there, whatever the real device uses.
const SectorSize = 512

// DiskStat is one row of /proc/diskstats (cumulative counters).
type DiskStat struct {
	Name           string
	Reads          uint64 // reads completed
	SectorsRead    uint64
	Writes         uint64 // writes completed
	SectorsWritten uint64
	IOTicksMs      uint64 // ms the device had I/O in flight ("busy" time)
}

// ParseDiskstats appends the rows of /proc/diskstats for which keep(name)
// returns true to out, and returns it. Pass out[:0] of a reused slice to
// avoid allocating each round.
//
// Columns: major minor name reads merged sectors_read ms_reading writes
// merged sectors_written ms_writing in_flight io_ticks weighted_ms ...
func ParseDiskstats(data []byte, keep func(name []byte) bool, out []DiskStat) ([]DiskStat, error) {
	var v [10]uint64
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		_, rest := nextField(line) // major
		_, rest = nextField(rest)  // minor
		name, rest := nextField(rest)
		if len(name) == 0 {
			return out, errSyntax
		}
		if keep != nil && !keep(name) {
			continue
		}
		if _, err := parseUints(rest, v[:]); err != nil {
			return out, err
		}
		out = append(out, DiskStat{
			Name:           string(name),
			Reads:          v[0],
			SectorsRead:    v[2],
			Writes:         v[4],
			SectorsWritten: v[6],
			IOTicksMs:      v[9],
		})
	}
	return out, nil
}

// skippedDiskPrefixes are virtual block devices that would only add noise.
var skippedDiskPrefixes = [][]byte{
	[]byte("loop"), []byte("ram"), []byte("zram"), []byte("fd"), []byte("sr"),
}

// IsVirtualDisk reports whether a block device name is a loop/ram/optical
// device that the agent ignores.
func IsVirtualDisk(name []byte) bool {
	for _, p := range skippedDiskPrefixes {
		if bytes.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
