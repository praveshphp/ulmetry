package tracestore

import (
	"os"
	"path/filepath"
	"time"

	"github.com/praveshphp/ulmetry/internal/store/snap"
)

// Snapshot writes a consistent copy of an org's trace store into dst (which
// must not exist yet) while the server keeps running. Orgs without traces
// are skipped.
func (m *Manager) Snapshot(orgID int64, dst string) error {
	if _, err := os.Stat(m.dir(orgID)); err != nil {
		return nil
	}
	s, err := m.get(orgID)
	if err != nil {
		return err
	}
	return s.backupTo(dst)
}

// backupTo pauses seals and retention (flushMu) so segments and the index
// agree, then copies: a Pebble checkpoint, hard links of the segments, and
// a copy of the WAL (the records not sealed yet). Appends continue meanwhile;
// those that arrive after the WAL copy are simply not in this backup.
func (s *store) backupTo(dst string) error {
	s.lastUsed.Store(time.Now().UnixNano()) // keep the idle closer away
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	if err := s.db.Checkpoint(filepath.Join(dst, "index")); err != nil {
		return err
	}
	// Sealed segments never change and the current one only grows; bytes
	// beyond what the index references are ignored on restore.
	if err := snap.Tree(filepath.Join(s.dir, "segments"), filepath.Join(dst, "segments"), snap.LinkOrCopy); err != nil {
		return err
	}
	s.walMu.Lock()
	defer s.walMu.Unlock()
	if err := s.walW.Flush(); err != nil {
		return err
	}
	return snap.Tree(filepath.Join(s.dir, "wal"), filepath.Join(dst, "wal"), snap.CopyFile)
}
