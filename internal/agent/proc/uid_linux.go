//go:build linux

package proc

import (
	"os"
	"syscall"
)

// ownerUID returns the owner of /proc/<pid>, which is the process's real
// user. Stat is cheaper than reading and parsing /proc/<pid>/status.
func ownerUID(path string) uint32 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	// FileInfo.Sys() is an interface{}; on Linux it holds *syscall.Stat_t.
	// The ", ok" form checks the type instead of panicking if it differs.
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Uid
	}
	return 0
}
