package store

import "time"

const hourMs = int64(3600000)

// RollupHourlySince (re)builds the hourly rollup for every (site, monitor) with
// raw results at or after `since`. It is idempotent: run it periodically over a
// small trailing window (to catch the in-progress hour and late arrivals) and
// once over the full retention to backfill. `since` is floored to the hour so a
// bucket is never partially recomputed. Checks inside a maintenance window are
// left out, so every uptime and SLA figure read from here excludes them; an
// hour entirely under maintenance holds no row, like an hour never measured.
func (s *Store) RollupHourlySince(since time.Time) error {
	from := (since.UnixMilli() / hourMs) * hourMs
	_, err := s.db.Exec(`
		INSERT INTO stats_hourly (site, monitor, bucket, total, ok_count, sum_ms, min_ms, max_ms)
		SELECT site, monitor, (checked_at/?)*? AS bucket,
		       COUNT(*),
		       SUM(ok),
		       COALESCE(SUM(CASE WHEN ok = 1 THEN latency_ms END), 0),
		       COALESCE(MIN(CASE WHEN ok = 1 THEN latency_ms END), 0),
		       COALESCE(MAX(CASE WHEN ok = 1 THEN latency_ms END), 0)
		FROM results WHERE checked_at >= ?
		AND NOT EXISTS (SELECT 1 FROM maintenance m WHERE m.monitor = results.monitor
			AND m.started_at <= results.checked_at AND m.ends_at > results.checked_at)
		GROUP BY site, monitor, bucket
		ON CONFLICT(site, monitor, bucket) DO UPDATE SET
			total = excluded.total, ok_count = excluded.ok_count, sum_ms = excluded.sum_ms,
			min_ms = excluded.min_ms, max_ms = excluded.max_ms`,
		hourMs, hourMs, from)
	return err
}

// MaxRollupBucket returns the most recent rolled-up hour; ok is false when the
// rollup is empty (first ever run → caller backfills the full retention).
func (s *Store) MaxRollupBucket() (time.Time, bool, error) {
	var b *int64
	if err := s.db.QueryRow(`SELECT MAX(bucket) FROM stats_hourly`).Scan(&b); err != nil {
		return time.Time{}, false, err
	}
	if b == nil {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(*b), true, nil
}

// LatencySeriesRollup returns average latency of successful checks for
// (site, monitor) since `since`, from the hourly rollup, grouped into buckets of
// bucketMs (which must be >= 1 hour). Used for wide windows (7d/30d/1y) so the
// scan is over pre-aggregated rows, not raw results.
func (s *Store) LatencySeriesRollup(site, monitor string, since time.Time, bucketMs int64) ([]LatencyPoint, error) {
	if bucketMs < hourMs {
		bucketMs = hourMs
	}
	rows, err := s.db.Query(`SELECT (bucket/?)*? AS b, SUM(sum_ms), SUM(ok_count)
		FROM stats_hourly
		WHERE site = ? AND monitor = ? AND bucket >= ? AND ok_count > 0
		GROUP BY b ORDER BY b`,
		bucketMs, bucketMs, site, monitor, (since.UnixMilli()/hourMs)*hourMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LatencyPoint
	for rows.Next() {
		var bucket, sumMS, okCount int64
		if err := rows.Scan(&bucket, &sumMS, &okCount); err != nil {
			return nil, err
		}
		if okCount > 0 {
			out = append(out, LatencyPoint{T: time.UnixMilli(bucket), MS: float64(sumMS) / float64(okCount)})
		}
	}
	return out, rows.Err()
}

// UptimeFromRollup returns the success fraction and total check count for
// (site, monitor) since `since`, summed from the hourly rollup.
func (s *Store) UptimeFromRollup(site, monitor string, since time.Time) (float64, int, error) {
	var ok, total int64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(ok_count),0), COALESCE(SUM(total),0)
		FROM stats_hourly WHERE site = ? AND monitor = ? AND bucket >= ?`,
		site, monitor, (since.UnixMilli()/hourMs)*hourMs).Scan(&ok, &total)
	if err != nil || total == 0 {
		return 0, int(total), err
	}
	return float64(ok) / float64(total), int(total), nil
}
