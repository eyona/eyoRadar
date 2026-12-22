package store

import (
	"database/sql"
	"time"
)

// SiteSummary is a node's activity as seen from stored results.
type SiteSummary struct {
	Site     string
	Monitors int
	LastSeen time.Time // newest result across the site (zero if none)
}

// summaryWindow bounds the raw-results half of the monitor count: wide enough
// to cover the hourly rollup's lag (a brand-new probe appears in raw results
// before its first bucket lands), narrow enough to stay a short range scan.
const summaryWindow = 6 * time.Hour

// SiteSummaries returns, per site, the number of distinct monitors that have
// reported and the timestamp of the newest result — used for the nodes view.
//
// One uniform, index-driven path per site: the newest result is a single seek
// on idx_results_site_time, and the monitor count unions the hourly rollup
// (the full retention at hour grain, so a probe on a 12h or daily interval
// still counts) with the recent raw results (covering the rollup's lag).
// Deletes purge stats_hourly, so a removed probe drops out of the count.
func (s *Store) SiteSummaries(sites []string) (map[string]SiteSummary, error) {
	out := make(map[string]SiteSummary, len(sites))
	recent := time.Now().Add(-summaryWindow).UnixMilli()
	for _, site := range sites {
		var last sql.NullInt64
		if err := s.db.QueryRow(`SELECT MAX(checked_at) FROM results WHERE site = ?`, site).Scan(&last); err != nil {
			return nil, err
		}
		sum := SiteSummary{Site: site}
		if last.Valid {
			sum.LastSeen = time.UnixMilli(last.Int64)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM (
				SELECT DISTINCT monitor FROM stats_hourly WHERE site = ?
				UNION
				SELECT DISTINCT monitor FROM results WHERE site = ? AND checked_at >= ?)`,
			site, site, recent).Scan(&sum.Monitors); err != nil {
			return nil, err
		}
		out[site] = sum
	}
	return out, nil
}

// SiteMonitors returns the distinct monitor names that have reported for a site,
// sorted — the probe list of a node.
func (s *Store) SiteMonitors(site string) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT monitor FROM results WHERE site = ? ORDER BY monitor`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
