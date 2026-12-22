package store

// probe_deployments records which agent sites a master has assigned a probe to.
// The master serves the assigned set per site over GET /api/assigned; each agent
// reconciles its managed probes to match on check-in.

// SetProbeDeployments replaces the set of sites a probe is deployed to. An empty
// slice clears every deployment for that probe.
func (s *Store) SetProbeDeployments(monitor string, sites []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM probe_deployments WHERE monitor = ?`, monitor); err != nil {
		return err
	}
	for _, site := range sites {
		if site == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO probe_deployments (monitor, site) VALUES (?, ?)`, monitor, site); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProbeDeploymentSites returns the sites a probe is deployed to, sorted.
func (s *Store) ProbeDeploymentSites(monitor string) ([]string, error) {
	return s.queryStrings(`SELECT site FROM probe_deployments WHERE monitor = ? ORDER BY site`, monitor)
}

// AssignedMonitors returns the probe names assigned to a site, sorted.
func (s *Store) AssignedMonitors(site string) ([]string, error) {
	return s.queryStrings(`SELECT monitor FROM probe_deployments WHERE site = ? ORDER BY monitor`, site)
}

func (s *Store) queryStrings(query string, args ...any) ([]string, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
