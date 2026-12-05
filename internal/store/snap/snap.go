// Package snap has file helpers for taking store snapshots (backups).
package snap

import (
	"io"
	"os"
	"path/filepath"
)

// CopyFile copies src to dst (created or truncated) and syncs it.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// LinkOrCopy hard-links src to dst, copying when linking isn't possible
// (another filesystem). A hard link is instant and uses no space; it is
// safe for files that are only ever appended to or replaced.
func LinkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return CopyFile(src, dst)
}

// Tree applies fn (LinkOrCopy or CopyFile) to every regular file directly
// inside srcDir, creating dstDir. A missing srcDir is not an error.
func Tree(srcDir, dstDir string, fn func(src, dst string) error) error {
	ents, err := os.ReadDir(srcDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		return err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		if err := fn(filepath.Join(srcDir, e.Name()), filepath.Join(dstDir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
