//go:build !linux

package logs

import "os"

// fileID is Linux-only. Elsewhere (development on Windows/macOS) it
// returns 0, and rotation is detected with os.SameFile on open files only.
func fileID(os.FileInfo) uint64 { return 0 }
