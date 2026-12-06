package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Host is a machine running ulm-agent.
type Host struct {
	ID              int64
	OrgID           int64
	MachineID       string
	Hostname        string
	OS              string
	Kernel          string
	Arch            string
	AgentVersion    string
	CPUCores        int
	MemTotalBytes   int64
	BootTime        int64
	IntervalSeconds int
	FirstSeenAt     time.Time
	LastSeenAt      time.Time
}

// HostSeen is one pending last-seen update.
type HostSeen struct {
	ID     int64
	SeenAt time.Time
}

const hostColumns = `id, org_id, machine_id, hostname, os, kernel, arch, agent_version,
	cpu_cores, mem_total_bytes, boot_time, interval_seconds, first_seen_at, last_seen_at`

// UpsertHost inserts a host or updates its descriptive fields, keyed by
// (org_id, machine_id). It returns the host's ID.
func (s *Store) UpsertHost(ctx context.Context, h Host) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO hosts (org_id, machine_id, hostname, os, kernel, arch, agent_version,
			cpu_cores, mem_total_bytes, boot_time, interval_seconds, first_seen_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, machine_id) DO UPDATE SET
			hostname = excluded.hostname, os = excluded.os, kernel = excluded.kernel,
			arch = excluded.arch, agent_version = excluded.agent_version,
			cpu_cores = excluded.cpu_cores, mem_total_bytes = excluded.mem_total_bytes,
			boot_time = excluded.boot_time, interval_seconds = excluded.interval_seconds,
			last_seen_at = excluded.last_seen_at
		RETURNING id`,
		h.OrgID, h.MachineID, h.Hostname, h.OS, h.Kernel, h.Arch, h.AgentVersion,
		h.CPUCores, h.MemTotalBytes, h.BootTime, h.IntervalSeconds,
		h.LastSeenAt.Unix(), h.LastSeenAt.Unix(),
	).Scan(&id)
	return id, err
}

// TouchHosts writes many last-seen times in one transaction. Ingest keeps
// them in memory and flushes every few seconds instead of per batch.
func (s *Store) TouchHosts(ctx context.Context, seen []HostSeen) error {
	if len(seen) == 0 {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `UPDATE hosts SET last_seen_at = MAX(last_seen_at, ?) WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, h := range seen {
			if _, err := stmt.ExecContext(ctx, h.SeenAt.Unix(), h.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListHosts returns all hosts of org, ordered by hostname.
func (s *Store) ListHosts(ctx context.Context, orgID int64) ([]Host, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+hostColumns+` FROM hosts WHERE org_id = ? ORDER BY hostname COLLATE NOCASE, id LIMIT 10000`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Host
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// GetHost returns one host of org. A host of another org is ErrNotFound.
func (s *Store) GetHost(ctx context.Context, orgID, hostID int64) (Host, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+hostColumns+` FROM hosts WHERE id = ? AND org_id = ?`, hostID, orgID)
	h, err := scanHost(row)
	if errors.Is(err, sql.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

// scanner is satisfied by both *sql.Row and *sql.Rows, so one scan
// function serves single-row and multi-row queries.
type scanner interface {
	Scan(dest ...any) error
}

func scanHost(r scanner) (Host, error) {
	var h Host
	var first, last int64
	err := r.Scan(&h.ID, &h.OrgID, &h.MachineID, &h.Hostname, &h.OS, &h.Kernel, &h.Arch,
		&h.AgentVersion, &h.CPUCores, &h.MemTotalBytes, &h.BootTime, &h.IntervalSeconds, &first, &last)
	h.FirstSeenAt = time.Unix(first, 0)
	h.LastSeenAt = time.Unix(last, 0)
	return h, err
}

// DeleteHost removes a host of an org (its metrics and logs stay until
// their retention ends). It frees the host's place in plan and licence
// limits.
func (s *Store) DeleteHost(ctx context.Context, orgID, hostID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM hosts WHERE id = ? AND org_id = ?`, hostID, orgID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
