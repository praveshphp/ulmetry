// Package procfs parses the Linux /proc and /sys files the agent needs.
//
// The parsers work on []byte and avoid strings.Fields / strconv on the hot
// path, so a collection round allocates almost nothing. Every parser is a pure
// function of the file contents, which makes them easy to test on Windows
// with captured fixtures (see testdata/).
package procfs

import (
	"bytes"
	"errors"
)

var errSyntax = errors.New("procfs: unexpected file format")

func isSpace(c byte) bool { return c == ' ' || c == '\t' }

// nextField returns the next space-separated field of b and what follows it.
// It returns an empty field when b holds no more fields.
func nextField(b []byte) (field, rest []byte) {
	i := 0
	for i < len(b) && isSpace(b[i]) {
		i++
	}
	j := i
	for j < len(b) && !isSpace(b[j]) {
		j++
	}
	return b[i:j], b[j:]
}

// nextLine splits b at the first newline. The newline itself is dropped.
func nextLine(b []byte) (line, rest []byte) {
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		return b, nil
	}
	return b[:i], b[i+1:]
}

// parseUint parses a base-10 unsigned integer without allocating.
func parseUint(b []byte) (uint64, error) {
	if len(b) == 0 {
		return 0, errSyntax
	}
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, errSyntax
		}
		d := uint64(c - '0')
		if n > (1<<64-1-d)/10 { // would overflow
			return 0, errSyntax
		}
		n = n*10 + d
	}
	return n, nil
}

// parseUints fills dst with the next len(dst) numeric fields of b and returns
// the remaining bytes. Missing trailing fields are left as zero, because
// older kernels print fewer columns.
func parseUints(b []byte, dst []uint64) ([]byte, error) {
	for i := range dst {
		var f []byte
		f, b = nextField(b)
		if len(f) == 0 {
			return b, nil
		}
		v, err := parseUint(f)
		if err != nil {
			return b, err
		}
		dst[i] = v
	}
	return b, nil
}

// parseFixed parses a non-negative decimal like "0.52" (as in /proc/loadavg
// and /proc/uptime) without allocating.
func parseFixed(b []byte) (float64, error) {
	if len(b) == 0 {
		return 0, errSyntax
	}
	var whole, frac, scale float64 = 0, 0, 1
	seenDot := false
	for _, c := range b {
		switch {
		case c == '.' && !seenDot:
			seenDot = true
		case c >= '0' && c <= '9':
			if seenDot {
				scale *= 10
				frac = frac*10 + float64(c-'0')
			} else {
				whole = whole*10 + float64(c-'0')
			}
		default:
			return 0, errSyntax
		}
	}
	// One division of two exact integers rounds correctly, so "2.72" gives
	// the same float64 as the literal 2.72 (whole + frac/scale would not).
	return (whole*scale + frac) / scale, nil
}
