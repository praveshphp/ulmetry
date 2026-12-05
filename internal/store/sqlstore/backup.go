package sqlstore

import (
	"context"
	"fmt"
)

// BackupTo writes a consistent copy of the database to path (which must
// not exist). VACUUM INTO reads one snapshot of the database, so writers
// can continue meanwhile.
func (s *Store) BackupTo(ctx context.Context, path string) error {
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("backup config db: %w", err)
	}
	return nil
}
