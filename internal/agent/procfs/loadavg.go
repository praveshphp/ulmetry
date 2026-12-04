package procfs

import "bytes"

// LoadAvg is /proc/loadavg: "0.52 0.58 0.59 2/1234 56789".
type LoadAvg struct {
	Load1, Load5, Load15 float64
	Running, Total       uint64 // runnable / total scheduling entities
}

// ParseLoadavg parses /proc/loadavg.
func ParseLoadavg(data []byte) (LoadAvg, error) {
	var l LoadAvg
	var err error
	var f []byte
	f, data = nextField(data)
	if l.Load1, err = parseFixed(f); err != nil {
		return l, err
	}
	f, data = nextField(data)
	if l.Load5, err = parseFixed(f); err != nil {
		return l, err
	}
	f, data = nextField(data)
	if l.Load15, err = parseFixed(f); err != nil {
		return l, err
	}
	f, _ = nextField(data)
	slash := bytes.IndexByte(f, '/')
	if slash < 0 {
		return l, errSyntax
	}
	if l.Running, err = parseUint(f[:slash]); err != nil {
		return l, err
	}
	if l.Total, err = parseUint(f[slash+1:]); err != nil {
		return l, err
	}
	return l, nil
}

// ParseUptime parses /proc/uptime ("12345.67 23456.78") and returns the
// first value: seconds since boot.
func ParseUptime(data []byte) (float64, error) {
	f, _ := nextField(bytes.TrimSpace(data))
	return parseFixed(f)
}
