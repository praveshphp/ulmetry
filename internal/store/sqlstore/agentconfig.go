package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// AgentConfigs returns an org's remote agent config: the org-wide YAML
// (host 0) and, when hostID > 0, that host's YAML. Missing ones are "".
func (s *Store) AgentConfigs(ctx context.Context, orgID, hostID int64) (orgYAML, hostYAML string, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT host_id, yaml FROM agent_configs WHERE org_id = ? AND host_id IN (0, ?)`, orgID, hostID)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var h int64
		var y string
		if err := rows.Scan(&h, &y); err != nil {
			return "", "", err
		}
		if h == 0 {
			orgYAML = y
		} else {
			hostYAML = y
		}
	}
	return orgYAML, hostYAML, rows.Err()
}

// SetAgentConfig stores (or, for an empty yaml, deletes) a remote config.
// hostID 0 is the org-wide config.
func (s *Store) SetAgentConfig(ctx context.Context, orgID, hostID int64, yaml string) error {
	if yaml == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM agent_configs WHERE org_id = ? AND host_id = ?`, orgID, hostID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_configs (org_id, host_id, yaml, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (org_id, host_id) DO UPDATE SET yaml = excluded.yaml, updated_at = excluded.updated_at`,
		orgID, hostID, yaml, time.Now().UnixMilli())
	return err
}

// HostInOrg reports whether a host belongs to an org (for callers that get
// a host ID from a client).
func (s *Store) HostInOrg(ctx context.Context, orgID, hostID int64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM hosts WHERE id = ? AND org_id = ?`, hostID, orgID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
