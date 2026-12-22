package store

import "database/sql"

// AgentRow is a peer node this hub polls (managed config). Durations are unit
// strings; empty means "use the default".
type AgentRow struct {
	Site         string
	URL          string
	Token        string
	PollInterval string
	StaleAfter   string
}

func (s *Store) CountAgents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM agents`).Scan(&n)
	return n, err
}

func (s *Store) ListAgents() ([]AgentRow, error) {
	rows, err := s.db.Query(`SELECT site, url, token, poll_interval, stale_after FROM agents ORDER BY site COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRow
	for rows.Next() {
		var a AgentRow
		if err := rows.Scan(&a.Site, &a.URL, &a.Token, &a.PollInterval, &a.StaleAfter); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAgent(site string) (AgentRow, error) {
	var a AgentRow
	err := s.db.QueryRow(`SELECT site, url, token, poll_interval, stale_after FROM agents WHERE site = ?`, site).
		Scan(&a.Site, &a.URL, &a.Token, &a.PollInterval, &a.StaleAfter)
	if err == sql.ErrNoRows {
		return AgentRow{}, ErrNotFound
	}
	return a, err
}

// AgentSiteByToken returns the site of the agent registered with the given
// bearer token, or ok=false. Used to authenticate an agent's check-in to its
// master (the same shared secret the master uses to poll the agent).
func (s *Store) AgentSiteByToken(token string) (string, bool, error) {
	if token == "" {
		return "", false, nil
	}
	var site string
	err := s.db.QueryRow(`SELECT site FROM agents WHERE token = ?`, token).Scan(&site)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return site, true, nil
}

func (s *Store) UpsertAgent(a AgentRow) error {
	_, err := s.db.Exec(`INSERT INTO agents (site, url, token, poll_interval, stale_after)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(site) DO UPDATE SET url = excluded.url, token = excluded.token,
			poll_interval = excluded.poll_interval, stale_after = excluded.stale_after`,
		a.Site, a.URL, a.Token, a.PollInterval, a.StaleAfter)
	return err
}

func (s *Store) DeleteAgent(site string) error {
	return oneRow(s.db.Exec(`DELETE FROM agents WHERE site = ?`, site))
}

// siteTables are the tables that key rows by site name. A table added to this
// family must be listed here, or renaming a node orphans its rows.
var siteTables = []string{
	"results", "incidents", "stats_hourly", "timings", "perf_baselines",
	"vitals", "vitals_state", "service_members", "probe_deployments",
}

// RenameSite renames an agent and carries its history — results, incidents,
// rollups, timings, references, service membership, deployments — in one
// transaction. The hub tags an agent's results with this name, not with the
// agent's own site setting, so nothing changes on the agent itself.
func (s *Store) RenameSite(oldName, newName string) error {
	if oldName == newName {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM agents WHERE site = ?`, newName).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrConflict
		}
		// Rows already under the new name (an old node of that name) would
		// collide on primary keys or mix two histories: refuse.
		if err := tx.QueryRow(`SELECT COUNT(*) FROM results WHERE site = ?`, newName).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrConflict
		}
		res, err := tx.Exec(`UPDATE agents SET site = ? WHERE site = ?`, newName, oldName)
		if err != nil {
			return err
		}
		if k, _ := res.RowsAffected(); k == 0 {
			return ErrNotFound
		}
		for _, t := range siteTables {
			if _, err := tx.Exec(`UPDATE `+t+` SET site = ? WHERE site = ?`, newName, oldName); err != nil {
				return err
			}
		}
		return nil
	})
}
