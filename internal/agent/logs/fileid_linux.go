//go:build linux

package logs

import (
	"os"
	"syscall"
)

// fileID returns the file's inode number. A rotated log keeps its inode
// under the new name, so the ID tells "same file" from "new file".
func fileID(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}
