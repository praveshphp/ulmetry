//go:build linux

package host

import "syscall"

// fsUsage returns the space and inode figures of the filesystem mounted at
// path, the same way `df` computes them.
func fsUsage(path string) (usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return usage{}, err
	}
	bsize := uint64(st.Bsize)
	return usage{
		Size:       st.Blocks * bsize,
		Used:       (st.Blocks - st.Bfree) * bsize,
		Avail:      st.Bavail * bsize, // free space usable by non-root users
		Inodes:     st.Files,
		InodesFree: st.Ffree,
	}, nil
}
