package store

import (
	"strings"
	"time"

	"eyoradar/internal/config"
)

// SLA report queries. Everything here reads the hourly rollup — the exact
// ok_count/total counters — so every percentage in a delivered report can be
// re-derived from the counters shipped alongside it. Windows are half-open
// [from, to) and hour-aligned: a boundary inside an hour is rounded UP so no
// out-of-window minutes ever leak into a contractual figure.

// BucketRow is one member's counters for one hour — the auditable source line
// of an SLA report.
type BucketRow struct {
	Site    string
	Monitor string
	Bucket  time.Time
	OKCount int64
	Total   int64
}

// ceilHour rounds t up to the next hour boundary (identity when aligned).
func ceilHour(t time.Time) int64 {
	return ((t.UnixMilli() + hourMs - 1) / hourMs) * hourMs
}

// ConsolidatedUptimeRange is ConsolidatedUptime over [from, to): per hour the
// members' ratios combine under the badge's policy, then average. hours is how
// many hour buckets held data — reports disclose it next to the window size,
// so a measurement gap is visible rather than silently counted as uptime.
func (s *Store) ConsolidatedUptimeRange(members []Target, from, to time.Time, policy string) (ratio float64, hours int, err error) {
	if len(members) == 0 {
		return 0, 0, nil
	}
	var conds []string
	args := []any{ceilHour(from), ceilHour(to)}
	for _, m := range members {
		conds = append(conds, "(site = ? AND monitor = ?)")
		args = append(args, m.Site, m.Monitor)
	}
	rows, err := s.db.Query(`SELECT bucket, ok_count, total FROM stats_hourly
		WHERE bucket >= ? AND bucket < ? AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY bucket`, args...)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	perHour := map[int64][]float64{}
	for rows.Next() {
		var bucket, okCount, total int64
		if err := rows.Scan(&bucket, &okCount, &total); err != nil {
			return 0, 0, err
		}
		if total > 0 {
			perHour[bucket] = append(perHour[bucket], float64(okCount)/float64(total))
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if len(perHour) == 0 {
		return 0, 0, nil
	}
	var sum float64
	for _, ratios := range perHour {
		sum += config.ConsolidateRatios(policy, ratios)
	}
	return sum / float64(len(perHour)), len(perHour), nil
}

// UptimeRange returns one member's success fraction and check count over
// [from, to), from the rollup counters.
func (s *Store) UptimeRange(site, monitor string, from, to time.Time) (float64, int, error) {
	var ok, total int64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(ok_count),0), COALESCE(SUM(total),0)
		FROM stats_hourly WHERE site = ? AND monitor = ? AND bucket >= ? AND bucket < ?`,
		site, monitor, ceilHour(from), ceilHour(to)).Scan(&ok, &total)
	if err != nil || total == 0 {
		return 0, int(total), err
	}
	return float64(ok) / float64(total), int(total), nil
}

// MemberBuckets returns the raw hourly counters of every member over
// [from, to), ordered by bucket then member — the CSV body of an SLA report.
func (s *Store) MemberBuckets(members []Target, from, to time.Time) ([]BucketRow, error) {
	if len(members) == 0 {
		return nil, nil
	}
	var conds []string
	args := []any{ceilHour(from), ceilHour(to)}
	for _, m := range members {
		conds = append(conds, "(site = ? AND monitor = ?)")
		args = append(args, m.Site, m.Monitor)
	}
	rows, err := s.db.Query(`SELECT site, monitor, bucket, ok_count, total FROM stats_hourly
		WHERE bucket >= ? AND bucket < ? AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY bucket, site, monitor`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BucketRow
	for rows.Next() {
		var r BucketRow
		var bucket int64
		if err := rows.Scan(&r.Site, &r.Monitor, &bucket, &r.OKCount, &r.Total); err != nil {
			return nil, err
		}
		r.Bucket = time.UnixMilli(bucket)
		out = append(out, r)
	}
	return out, rows.Err()
}

// IncidentsOverlapping returns the incidents of (site, monitor) that overlap
// [from, to), oldest first — the narrative side of an SLA report (the figures
// come from the counters). An open incident overlaps any window it started in.
func (s *Store) IncidentsOverlapping(site, monitor string, from, to time.Time) ([]Incident, error) {
	return s.scanIncidents(s.db.Query(`SELECT id, site, monitor, started_at, resolved_at, reason FROM incidents
		WHERE site = ? AND monitor = ? AND started_at < ?
		AND (resolved_at IS NULL OR resolved_at > ?)
		ORDER BY started_at`, site, monitor, to.UnixMilli(), from.UnixMilli()))
}
