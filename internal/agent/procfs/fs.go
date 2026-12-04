package procfs

import (
	"io"
	"os"
	"path/filepath"
)

// FS reads files below a /proc and /sys root. The roots are configurable so
// the agent can run in a container with the host's /proc mounted elsewhere
// (e.g. /host/proc), and so tests can point at fixtures.
//
// FS keeps one reusable read buffer, so it is NOT safe for concurrent use:
// give each collector goroutine its own FS.
type FS struct {
	ProcRoot string
	SysRoot  string
	buf      []byte
}

// NewFS returns an FS rooted at procRoot and sysRoot ("/proc", "/sys" on a
// normal host).
func NewFS(procRoot, sysRoot string) *FS {
	return &FS{ProcRoot: procRoot, SysRoot: sysRoot, buf: make([]byte, 0, 16*1024)}
}

// Read returns the contents of <ProcRoot>/<name>. The returned slice points
// into the FS's buffer and is only valid until the next Read call.
//
// /proc files report size 0 in stat, so we cannot pre-size the buffer;
// instead we read until EOF and grow the buffer when it fills up.
func (fs *FS) Read(name string) ([]byte, error) {
	return fs.readPath(filepath.Join(fs.ProcRoot, name))
}

// ReadSys is Read for files below SysRoot.
func (fs *FS) ReadSys(name string) ([]byte, error) {
	return fs.readPath(filepath.Join(fs.SysRoot, name))
}

func (fs *FS) readPath(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// defer runs when readPath returns, whichever return path is taken.
	defer f.Close()

	buf := fs.buf[:0]
	for {
		if len(buf) == cap(buf) {
			// Grow: append one byte to let the runtime pick a bigger capacity,
			// then step back so the new space is free for reading.
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	fs.buf = buf // keep the (possibly grown) buffer for next time
	return buf, nil
}

// SysExists reports whether <SysRoot>/<name> exists.
func (fs *FS) SysExists(name string) bool {
	_, err := os.Stat(filepath.Join(fs.SysRoot, name))
	return err == nil
}
