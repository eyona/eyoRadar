package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// MonitorRow is a monitor definition persisted for runtime CRUD. yaml_text is
// the monitor's own YAML document, parsed by the config package.
type MonitorRow struct {
	ID       int64
	Name     string
	Type     string
	Group    string
	Enabled  bool
	YAML     string
	Position int
	Source   string // "" = local to this node, "hub" = pushed by the master
}

func (s *Store) CountMonitors() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM monitors`).Scan(&n)
	return n, err
}

func (s *Store) ListMonitors() ([]MonitorRow, error) {
	rows, err := s.db.Query(`SELECT id, name, type, group_name, enabled, yaml_text, position, source
		FROM monitors ORDER BY position, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MonitorRow
	for rows.Next() {
		var m MonitorRow
		var enabled int
		if err := rows.Scan(&m.ID, &m.Name, &m.Type, &m.Group, &enabled, &m.YAML, &m.Position, &m.Source); err != nil {
			return nil, err
		}
		m.Enabled = enabled == 1
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) GetMonitor(name string) (MonitorRow, error) {
	var m MonitorRow
	var enabled int
	err := s.db.QueryRow(`SELECT id, name, type, group_name, enabled, yaml_text, position, source
		FROM monitors WHERE name = ?`, name).Scan(&m.ID, &m.Name, &m.Type, &m.Group, &enabled, &m.YAML, &m.Position, &m.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return MonitorRow{}, ErrNotFound
	}
	if err != nil {
		return MonitorRow{}, err
	}
	m.Enabled = enabled == 1
	return m, nil
}

// UpsertManagedMonitor stores a probe pushed by the master (source='hub'). It
// never clobbers a probe defined locally on this node: if a row with that name
// exists and is local, the upsert is a no-op (the ON CONFLICT update is gated on
// source='hub'), protecting the agent's own definitions.
func (s *Store) UpsertManagedMonitor(name, typ, group, yamlText string) error {
	_, err := s.db.Exec(`INSERT INTO monitors (name, type, group_name, yaml_text, source, position)
		VALUES (?, ?, ?, ?, 'hub', (SELECT COALESCE(MAX(position), 0) + 1 FROM monitors))
		ON CONFLICT(name) DO UPDATE SET type = excluded.type, group_name = excluded.group_name,
			yaml_text = excluded.yaml_text
		WHERE monitors.source = 'hub'`, name, typ, group, yamlText)
	return err
}

// ImportMonitorIfAbsent seeds a YAML-defined monitor into the database if no row
// with that name exists yet. It reports whether a row was inserted.
func (s *Store) ImportMonitorIfAbsent(name, typ, group, yamlText string) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO monitors (name, type, group_name, yaml_text, position)
		VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM monitors))
		ON CONFLICT(name) DO NOTHING`, name, typ, group, yamlText)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UpsertMonitor creates a monitor or replaces an existing one by name. On update
// the position and enabled flag are preserved.
func (s *Store) UpsertMonitor(name, typ, group, yamlText string) error {
	_, err := s.db.Exec(`INSERT INTO monitors (name, type, group_name, yaml_text, position)
		VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM monitors))
		ON CONFLICT(name) DO UPDATE SET type = excluded.type, group_name = excluded.group_name,
			yaml_text = excluded.yaml_text`, name, typ, group, yamlText)
	return err
}

func (s *Store) SetMonitorEnabled(name string, enabled bool) error {
	return oneRow(s.db.Exec(`UPDATE monitors SET enabled = ? WHERE name = ?`, boolToInt(enabled), name))
}

func (s *Store) DeleteMonitor(name string) error {
	return oneRow(s.db.Exec(`DELETE FROM monitors WHERE name = ?`, name))
}

// Tables referencing a probe by name, beyond monitors itself: results,
// incidents, stats_hourly, timings and perf_baselines hold its per-site data;
// service_members, status_page_monitors, probe_deployments and perf_drift
// (scope "probe") hold name-keyed references; vitals and vitals_state hold the
// lab worker's data, keyed by the worker's site rather than a node's.
// A table added to this family must be covered BOTH by renameMonitorTx (carry
// the rows to the new name) and by the delete paths below (purge them) —
// a miss on either side leaves orphans that later make a rename collide on a
// primary key or inflate rollup-based counts.

// DeleteMonitorData removes the results, incidents and hourly rollups of a
// (site, monitor) — used when a probe is deleted so it stops lingering (node
// detail, incidents, auto-services) and its open incident doesn't dangle
// forever.
func (s *Store) DeleteMonitorData(site, monitor string) error {
	return s.withTx(func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM results WHERE site = ? AND monitor = ?`,
			`DELETE FROM incidents WHERE site = ? AND monitor = ?`,
			`DELETE FROM stats_hourly WHERE site = ? AND monitor = ?`,
			`DELETE FROM timings WHERE site = ? AND monitor = ?`,
			`DELETE FROM perf_baselines WHERE site = ? AND monitor = ?`,
		} {
			if _, err := tx.Exec(q, site, monitor); err != nil {
				return err
			}
		}
		return nil
	})
}

// RenameMonitor renames a probe and carries everything that references it by
// name along with it — history (results, incidents, hourly rollups), service
// membership, status-page entries and agent deployments — in one transaction.
// Without this, renaming a probe would orphan its history under the old name
// and create a fresh, empty probe under the new one.
//
// Rows are moved across every site, not just the local one: on a master, a
// deployed probe's rows are tagged with each agent's site, and the agents rename
// their copy on the next check-in.
func (s *Store) RenameMonitor(oldName, newName string) error {
	if oldName == newName {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		return renameMonitorTx(tx, oldName, newName)
	})
}

// ApplyMonitor persists a probe edit atomically: the optional rename (which
// moves history and references) and the definition upsert commit together.
// Split in two transactions, a failure between them would leave the row named
// one thing while its yaml_text says another — and since the effective config
// is rebuilt from yaml_text, the old name would resurrect in the live set
// while every DB lookup keys on the new one.
func (s *Store) ApplyMonitor(renameFrom, name, typ, group, yamlText string) error {
	return s.withTx(func(tx *sql.Tx) error {
		if renameFrom != "" && renameFrom != name {
			if err := renameMonitorTx(tx, renameFrom, name); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO monitors (name, type, group_name, yaml_text, position)
			VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM monitors))
			ON CONFLICT(name) DO UPDATE SET type = excluded.type, group_name = excluded.group_name,
				yaml_text = excluded.yaml_text`, name, typ, group, yamlText)
		return err
	})
}

func renameMonitorTx(tx *sql.Tx, oldName, newName string) error {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM monitors WHERE name = ?`, newName).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("a probe named %q already exists", newName)
	}
	res, err := tx.Exec(`UPDATE monitors SET name = ? WHERE name = ?`, newName, oldName)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrNotFound
	}
	// results is the big table, and both its indexes lead with site: a bare
	// `WHERE monitor = ?` would rewrite it behind a full scan while holding the
	// write lock, stalling every insert and read on the single connection. The
	// distinct-site list is an index skip, and each per-site UPDATE a seek.
	sites, err := distinctSites(tx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		if _, err := tx.Exec(`UPDATE results SET monitor = ? WHERE site = ? AND monitor = ?`,
			newName, site, oldName); err != nil {
			return fmt.Errorf("renaming in results: %w", err)
		}
	}
	// timings is small (one row per probe and node every few minutes); OR IGNORE
	// skips a sample colliding with one already under the new name, and the
	// DELETE drops it rather than leave it orphaned under the old one.
	if _, err := tx.Exec(`UPDATE OR IGNORE timings SET monitor = ? WHERE monitor = ?`, newName, oldName); err != nil {
		return fmt.Errorf("renaming in timings: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM timings WHERE monitor = ?`, oldName); err != nil {
		return fmt.Errorf("renaming in timings: %w", err)
	}
	// Same for the drift reference (one per node) and a probe-level threshold.
	for _, q := range []string{
		`UPDATE OR IGNORE perf_baselines SET monitor = ? WHERE monitor = ?`,
		`UPDATE OR IGNORE perf_drift SET key = ? WHERE scope = 'probe' AND key = ?`,
	} {
		if _, err := tx.Exec(q, newName, oldName); err != nil {
			return fmt.Errorf("renaming perf state: %w", err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM perf_baselines WHERE monitor = ?`, oldName); err != nil {
		return fmt.Errorf("renaming perf state: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM perf_drift WHERE scope = 'probe' AND key = ?`, oldName); err != nil {
		return fmt.Errorf("renaming perf state: %w", err)
	}
	// Lab vitals: keyed by the worker's site, carried whole.
	for _, q := range []string{
		`UPDATE OR IGNORE vitals SET monitor = ? WHERE monitor = ?`,
		`UPDATE OR IGNORE vitals_state SET monitor = ? WHERE monitor = ?`,
		`UPDATE OR IGNORE vitals_assign SET monitor = ? WHERE monitor = ?`,
	} {
		if _, err := tx.Exec(q, newName, oldName); err != nil {
			return fmt.Errorf("renaming vitals: %w", err)
		}
	}
	for _, q := range []string{`DELETE FROM vitals WHERE monitor = ?`, `DELETE FROM vitals_state WHERE monitor = ?`,
		`DELETE FROM vitals_assign WHERE monitor = ?`} {
		if _, err := tx.Exec(q, oldName); err != nil {
			return fmt.Errorf("renaming vitals: %w", err)
		}
	}
	if _, err := tx.Exec(`UPDATE incidents SET monitor = ? WHERE monitor = ?`, newName, oldName); err != nil {
		return fmt.Errorf("renaming in incidents: %w", err)
	}
	// Rollup buckets may already exist under the new name — same-named probes
	// across sites are one logical service by design, and older databases can
	// hold leftovers of a deleted probe. Merge into them instead of colliding on
	// the primary key. min_ms uses 0 as "no successful check in this bucket",
	// so a plain MIN would wrongly prefer the sentinel.
	if _, err := tx.Exec(`INSERT INTO stats_hourly (site, monitor, bucket, total, ok_count, sum_ms, min_ms, max_ms)
		SELECT site, ?1, bucket, total, ok_count, sum_ms, min_ms, max_ms FROM stats_hourly WHERE monitor = ?2
		ON CONFLICT(site, monitor, bucket) DO UPDATE SET
			total    = total + excluded.total,
			ok_count = ok_count + excluded.ok_count,
			sum_ms   = sum_ms + excluded.sum_ms,
			min_ms   = CASE WHEN min_ms = 0 THEN excluded.min_ms
			                WHEN excluded.min_ms = 0 THEN min_ms
			                ELSE MIN(min_ms, excluded.min_ms) END,
			max_ms   = MAX(max_ms, excluded.max_ms)`, newName, oldName); err != nil {
		return fmt.Errorf("renaming in stats_hourly: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM stats_hourly WHERE monitor = ?`, oldName); err != nil {
		return fmt.Errorf("renaming in stats_hourly: %w", err)
	}
	// The reference tables carry the name in their primary key: when the target
	// row already exists (leftover of a deleted probe, or both names already
	// members of the same service), drop the old row rather than collide on the
	// key, then move the rest.
	for _, t := range []struct{ table, same string }{
		{"service_members", "d.service_id = o.service_id AND d.site = o.site"},
		{"status_page_monitors", "d.page_id = o.page_id"},
		{"probe_deployments", "d.site = o.site"},
	} {
		if _, err := tx.Exec(`DELETE FROM `+t.table+` AS o WHERE o.monitor = ?1 AND EXISTS
			(SELECT 1 FROM `+t.table+` d WHERE d.monitor = ?2 AND `+t.same+`)`, oldName, newName); err != nil {
			return fmt.Errorf("renaming in %s: %w", t.table, err)
		}
		if _, err := tx.Exec(`UPDATE `+t.table+` SET monitor = ?1 WHERE monitor = ?2`, newName, oldName); err != nil {
			return fmt.Errorf("renaming in %s: %w", t.table, err)
		}
	}
	return nil
}

// distinctSites lists the sites present in results: DISTINCT on the leading
// column of idx_results_site_time is an index skip, not a table scan.
func distinctSites(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query(`SELECT DISTINCT site FROM results`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteMonitorFully removes a probe's definition, its local data (results,
// incidents, hourly rollups), its service/status-page memberships and its
// deployment assignments in a single transaction, so a failed delete never
// leaves a half-removed probe — and no orphan row that a later rename to this
// name would collide with. Agent-site results/incidents/rollups are reaped
// separately once the agent stops reporting the probe. Returns ErrNotFound
// when no probe by that name exists.
func (s *Store) DeleteMonitorFully(site, monitor string) error {
	return s.withTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM monitors WHERE name = ?`, monitor)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		for _, q := range []string{
			`DELETE FROM results WHERE site = ? AND monitor = ?`,
			`DELETE FROM incidents WHERE site = ? AND monitor = ?`,
			`DELETE FROM stats_hourly WHERE site = ? AND monitor = ?`,
			`DELETE FROM timings WHERE site = ? AND monitor = ?`,
			`DELETE FROM perf_baselines WHERE site = ? AND monitor = ?`,
		} {
			if _, err := tx.Exec(q, site, monitor); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`DELETE FROM probe_deployments WHERE monitor = ?`,
			`DELETE FROM service_members WHERE monitor = ?`,
			`DELETE FROM status_page_monitors WHERE monitor = ?`,
			`DELETE FROM perf_drift WHERE scope = 'probe' AND key = ?`,
			`DELETE FROM vitals WHERE monitor = ?`,
			`DELETE FROM vitals_state WHERE monitor = ?`,
			`DELETE FROM vitals_assign WHERE monitor = ?`,
		} {
			if _, err := tx.Exec(q, monitor); err != nil {
				return err
			}
		}
		return nil
	})
}
