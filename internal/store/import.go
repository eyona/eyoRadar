package store

import (
	"database/sql"
	"time"
)

// HourStat is one hour of a probe's counters, as stats_hourly holds them.
type HourStat struct {
	Hour                time.Time
	Total, OK           int64
	SumMS, MinMS, MaxMS int64 // over successful checks
}

// ImportedProbe is a probe brought from another monitoring tool, with its past.
type ImportedProbe struct {
	Name, Type, Group, YAML string
	Enabled                 bool
	Hours                   []HourStat
	Incidents               []Incident // closed ones; Site and Monitor are ignored
}

// Imported says what ImportProbe did.
type Imported struct {
	Created   bool // false: a probe of that name was there, and is left as it is
	Hours     int
	Incidents int
	From      time.Time // oldest hour written
}

// ImportProbe adds a probe and its history, all or nothing. An existing probe of
// that name keeps its definition. History only goes before the first thing
// already known of (site, name): nothing measured here is altered, and running
// the same import again adds nothing. With dryRun everything is undone at the
// end, so what it reports is exactly what a real run would do.
func (s *Store) ImportProbe(site string, p ImportedProbe, dryRun bool) (Imported, error) {
	var res Imported
	tx, err := s.db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	r, err := tx.Exec(`INSERT INTO monitors (name, type, group_name, yaml_text, enabled, position)
		VALUES (?, ?, ?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM monitors))
		ON CONFLICT(name) DO NOTHING`, p.Name, p.Type, p.Group, p.YAML, boolToInt(p.Enabled))
	if err != nil {
		return res, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return res, err
	}
	res.Created = n > 0

	var first sql.NullInt64
	if err := tx.QueryRow(`SELECT MIN(t) FROM (
		SELECT MIN(checked_at) AS t FROM results WHERE site = ?1 AND monitor = ?2
		UNION ALL SELECT MIN(bucket) FROM stats_hourly WHERE site = ?1 AND monitor = ?2
		UNION ALL SELECT MIN(started_at) FROM incidents WHERE site = ?1 AND monitor = ?2)`,
		site, p.Name).Scan(&first); err != nil {
		return res, err
	}
	before := int64(1<<63 - 1)
	if first.Valid {
		before = first.Int64 / hourMs * hourMs
	}

	ins, err := tx.Prepare(`INSERT INTO stats_hourly (site, monitor, bucket, total, ok_count, sum_ms, min_ms, max_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return res, err
	}
	defer ins.Close()
	for _, h := range p.Hours {
		bucket := h.Hour.UnixMilli() / hourMs * hourMs
		if bucket >= before {
			continue
		}
		if _, err := ins.Exec(site, p.Name, bucket, h.Total, h.OK, h.SumMS, h.MinMS, h.MaxMS); err != nil {
			return res, err
		}
		if res.Hours++; res.From.IsZero() || h.Hour.Before(res.From) {
			res.From = h.Hour
		}
	}
	for _, i := range p.Incidents {
		start, end := i.StartedAt.UnixMilli(), min(i.ResolvedAt.UnixMilli(), before)
		if start >= end {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO incidents (site, monitor, started_at, resolved_at, reason)
			VALUES (?, ?, ?, ?, ?)`, site, p.Name, start, end, i.Reason); err != nil {
			return res, err
		}
		res.Incidents++
	}
	if dryRun {
		return res, nil
	}
	return res, tx.Commit()
}
