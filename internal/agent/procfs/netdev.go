package procfs

import "bytes"

// NetStat is one interface row of /proc/net/dev (cumulative counters).
type NetStat struct {
	Iface                        string
	RxBytes, RxPackets, RxErrors uint64 // errors include drops
	TxBytes, TxPackets, TxErrors uint64
}

// ParseNetDev appends the interfaces of /proc/net/dev for which keep(name)
// returns true to out. The first two lines are headers. A row looks like
// "  eth0: 1234 56 0 0 0 0 0 0 7890 12 0 0 0 0 0 0"; on old kernels a big
// counter can touch the colon ("eth0:123456"), so we split on ':' first.
func ParseNetDev(data []byte, keep func(name []byte) bool, out []NetStat) ([]NetStat, error) {
	var v [16]uint64
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			continue // header or blank line
		}
		name := bytes.TrimSpace(line[:colon])
		if keep != nil && !keep(name) {
			continue
		}
		clear(v[:])
		if _, err := parseUints(line[colon+1:], v[:]); err != nil {
			return out, err
		}
		out = append(out, NetStat{
			Iface:     string(name),
			RxBytes:   v[0],
			RxPackets: v[1],
			RxErrors:  v[2] + v[3],
			TxBytes:   v[8],
			TxPackets: v[9],
			TxErrors:  v[10] + v[11],
		})
	}
	return out, nil
}

// IsVirtualIface reports whether an interface is loopback or a per-container
// veth pair; those are skipped to keep series counts low.
func IsVirtualIface(name []byte) bool {
	return bytes.Equal(name, []byte("lo")) || bytes.HasPrefix(name, []byte("veth"))
}
