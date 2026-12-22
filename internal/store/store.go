// Package store persists check results and incidents in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	_ "modernc.org/sqlite" // pure-Go database/sql driver "sqlite"
)

type Store struct {
	db *sql.DB
}

type ResultRow struct {
	Time    time.Time
	OK      bool
	Warning bool // ok result carrying a condition worth surfacing (cert nearing expiry)
	Latency time.Duration
	Message string
}

type Incident struct {
	ID         int64
	Site       string
	Monitor    string
	StartedAt  time.Time
	ResolvedAt time.Time // zero while open
	Reason     string
}

func (i Incident) Open() bool { return i.ResolvedAt.IsZero() }

func (i Incident) Duration() time.Duration {
	if i.Open() {
		return time.Since(i.StartedAt)
	}
	return i.ResolvedAt.Sub(i.StartedAt)
}

// A check is identified by (site, monitor): the same monitor name may be
// probed from several sites (multi-site consolidation). Existing single-site
// databases use the default site "local", so nothing changes for them.
const schema = `
CREATE TABLE IF NOT EXISTS results (
    id         INTEGER PRIMARY KEY,
    site       TEXT    NOT NULL DEFAULT 'local',
    monitor    TEXT    NOT NULL,
    checked_at INTEGER NOT NULL,
    ok         INTEGER NOT NULL,
    warning    INTEGER NOT NULL DEFAULT 0,
    latency_ms INTEGER NOT NULL,
    message    TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS incidents (
    id          INTEGER PRIMARY KEY,
    site        TEXT    NOT NULL DEFAULT 'local',
    monitor     TEXT    NOT NULL,
    started_at  INTEGER NOT NULL,
    resolved_at INTEGER,
    reason      TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS users (
    id         INTEGER PRIMARY KEY,
    username   TEXT    NOT NULL UNIQUE,
    pass_hash  TEXT    NOT NULL,
    role       TEXT    NOT NULL DEFAULT 'user',
    scope      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    token      TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS monitors (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    type       TEXT    NOT NULL,
    group_name TEXT    NOT NULL DEFAULT '',
    enabled    INTEGER NOT NULL DEFAULT 1,
    yaml_text  TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS status_pages (
    id         INTEGER PRIMARY KEY,
    slug       TEXT    NOT NULL UNIQUE,
    title      TEXT    NOT NULL DEFAULT '',
    is_default INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS status_page_monitors (
    page_id  INTEGER NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
    monitor  TEXT    NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (page_id, monitor)
);

CREATE TABLE IF NOT EXISTS settings (
    id                        INTEGER PRIMARY KEY CHECK (id = 1),
    site_title                TEXT    NOT NULL DEFAULT '',
    consolidation             TEXT    NOT NULL DEFAULT 'all-up',
    default_interval          TEXT    NOT NULL DEFAULT '60s',
    default_timeout           TEXT    NOT NULL DEFAULT '10s',
    default_failure_threshold INTEGER NOT NULL DEFAULT 3,
    default_realert           TEXT    NOT NULL DEFAULT '0s',
    default_alerts            TEXT    NOT NULL DEFAULT '',
    auto_service_by_name      INTEGER NOT NULL DEFAULT 0,
    results_retention         TEXT    NOT NULL DEFAULT '',
    incidents_retention       TEXT    NOT NULL DEFAULT '',
    default_retries           INTEGER NOT NULL DEFAULT 0,
    description               TEXT    NOT NULL DEFAULT '',
    success_retention         TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS alerts (
    name          TEXT PRIMARY KEY,
    type          TEXT NOT NULL DEFAULT '',
    url           TEXT NOT NULL DEFAULT '',
    username      TEXT NOT NULL DEFAULT '',
    password      TEXT NOT NULL DEFAULT '',
    number        TEXT NOT NULL DEFAULT '',
    recipients    TEXT NOT NULL DEFAULT '',
    fallback_urls TEXT NOT NULL DEFAULT ''
);

-- Alert routing by placement: "category" or "category/group" -> channels.
-- replace_defaults = 0 adds to the default channels, 1 replaces them.
CREATE TABLE IF NOT EXISTS alert_routes (
    selector         TEXT PRIMARY KEY,
    alerts           TEXT NOT NULL DEFAULT '',
    replace_defaults INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS agents (
    site          TEXT PRIMARY KEY,
    url           TEXT NOT NULL,
    token         TEXT NOT NULL,
    poll_interval TEXT NOT NULL DEFAULT '',
    stale_after   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS services (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    title      TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS service_members (
    service_id INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    site       TEXT    NOT NULL,
    monitor    TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (service_id, site, monitor)
);

CREATE TABLE IF NOT EXISTS status_page_services (
    page_id  INTEGER NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
    service  TEXT    NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (page_id, service)
);

CREATE TABLE IF NOT EXISTS probe_deployments (
    monitor TEXT NOT NULL,
    site    TEXT NOT NULL,
    PRIMARY KEY (monitor, site)
);

-- Hourly rollup of results, so a wide chart/uptime window reads a few hundred
-- pre-aggregated rows instead of scanning a year of raw checks. sum_ms/min_ms/
-- max_ms/ok_count are over successful checks (ok=1); total counts every check.
CREATE TABLE IF NOT EXISTS stats_hourly (
    site     TEXT    NOT NULL,
    monitor  TEXT    NOT NULL,
    bucket   INTEGER NOT NULL,   -- hour start, unix ms
    total    INTEGER NOT NULL,
    ok_count INTEGER NOT NULL,
    sum_ms   INTEGER NOT NULL,
    min_ms   INTEGER NOT NULL,
    max_ms   INTEGER NOT NULL,
    PRIMARY KEY (site, monitor, bucket)
);
`

// index creation runs after the (idempotent) site-column migration so that the
// composite indexes can reference the column on upgraded databases too.
const indexes = `
CREATE INDEX IF NOT EXISTS idx_incidents_site_monitor ON incidents(site, monitor, started_at DESC);
-- The primary key already is (site, monitor, bucket): a second index on it only
-- doubled the rollup's writes.
DROP INDEX IF EXISTS idx_stats_hourly;
-- Node summaries ask for "the freshest result of this site": with this index it
-- is a seek to the end of the site's range, not a scan of the whole history.
CREATE INDEX IF NOT EXISTS idx_results_site_time ON results(site, checked_at DESC);
-- Wide-window error tables ask "which checks failed over a month/year": for a
-- healthy monitor that is a walk over the whole window on the covering index.
-- This partial index holds only the (rare) failures, so it is a direct seek.
CREATE INDEX IF NOT EXISTS idx_results_failures ON results(site, monitor, checked_at DESC) WHERE ok = 0;
`

func Open(path string) (*Store, error) {
	// auto_vacuum(INCREMENTAL) takes effect on databases created by this open
	// (it must be set before the first table exists); on an existing database it
	// is recorded but inert until a one-off VACUUM — see the README's storage
	// section. With it, Prune's incremental_vacuum hands freed pages back to the
	// filesystem instead of leaving the file at its high-water mark forever.
	db, err := sql.Open("sqlite", path+"?_pragma=auto_vacuum(INCREMENTAL)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	// All writes go through the single pipeline consumer; one connection
	// keeps SQLite locking trivial.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating schema: %w", err)
	}
	// Idempotent upgrade of pre-multi-site databases.
	for _, table := range []string{"results", "incidents"} {
		if err := s.addColumnIfMissing(table, "site", "TEXT NOT NULL DEFAULT 'local'"); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating %s: %w", table, err)
		}
	}
	// Default-status-page marker, added to existing databases.
	if err := s.addColumnIfMissing("status_pages", "is_default", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating status_pages: %w", err)
	}
	if err := s.addColumnIfMissing("settings", "auto_service_by_name", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating settings: %w", err)
	}
	// Configurable retention, split between raw results (stats) and incidents
	// (alerts); empty means fall back to the node's file retention.
	for _, col := range []string{"results_retention", "incidents_retention"} {
		if err := s.addColumnIfMissing("settings", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrating settings: %w", err)
		}
	}
	// HA Signal gateways: extra endpoints tried in order when the primary fails.
	if err := s.addColumnIfMissing("settings", "description", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating settings: %w", err)
	}
	if err := s.addColumnIfMissing("settings", "default_retries", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating settings: %w", err)
	}
	// Shorter retention for raw ok=1 rows; empty keeps the pre-split behaviour
	// on upgraded databases (successes follow results_retention).
	if err := s.addColumnIfMissing("settings", "success_retention", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating settings: %w", err)
	}
	// Warning flag on results: an ok check carrying a condition
	// worth surfacing (cert nearing expiry). Additive — history preserved.
	if err := s.addColumnIfMissing("results", "warning", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating results: %w", err)
	}
	if err := s.addColumnIfMissing("alerts", "fallback_urls", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating alerts: %w", err)
	}
	// Origin of a monitor row: '' = defined on this node, 'hub' = pushed by the
	// master (agent side, reconciled from check-ins).
	if err := s.addColumnIfMissing("monitors", "source", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating monitors: %w", err)
	}
	// Per-user dashboard scope (category or category/group entries). Empty on
	// upgraded databases: existing accounts keep seeing everything.
	if err := s.addColumnIfMissing("users", "scope", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating users: %w", err)
	}
	// Covering index for aggregations: including ok + latency_ms lets uptime and
	// latency queries run index-only (no per-row table lookup). Replaces the old
	// non-covering (site, monitor, checked_at) index.
	if _, err := db.Exec(`DROP INDEX IF EXISTS idx_results_site_monitor_time;
		CREATE INDEX IF NOT EXISTS idx_results_cover ON results(site, monitor, checked_at DESC, ok, latency_ms);`); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating results index: %w", err)
	}
	if _, err := db.Exec(timingsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating timings: %w", err)
	}
	if _, err := db.Exec(perfSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating perf tables: %w", err)
	}
	if _, err := db.Exec(vitalsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating vitals: %w", err)
	}
	if err := s.migrateVitalsReported(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating vitals_state: %w", err)
	}
	if err := s.addColumnIfMissing("vitals", "took_ms", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating vitals: %w", err)
	}
	if _, err := db.Exec(labWorkersSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating lab workers: %w", err)
	}
	if _, err := db.Exec(tokensSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating api tokens: %w", err)
	}
	if _, err := db.Exec(embedsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating embeds: %w", err)
	}
	if _, err := db.Exec(maintenanceSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating maintenance: %w", err)
	}
	if _, err := db.Exec(indexes); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating indexes: %w", err)
	}
	if err := s.optimize(true); err != nil {
		// Only the planner's statistics: queries are slower without them, not
		// wrong, so a full disk or a busy database must not stop the node.
		slog.Warn("analysing the database", "error", err)
	}
	return s, nil
}

// optimize keeps the planner's statistics current. Without them (sqlite_stat1
// empty — never analysed before 2026-10-08) SQLite read the whole results
// index for every "latest per probe" or DISTINCT query: 250 ms for the
// down-now count on every page, 100 ms per node on every dashboard refresh,
// 450 ms for the auto-services — on the single connection, so inserts and
// every other request waited behind them. With the statistics, these take a
// millisecond. analysis_limit samples each index instead of reading it all
// (0.2 s on 6M rows, against 3 s for a full ANALYZE); at open, every table is
// checked, after that only those the queries used.
func (s *Store) optimize(all bool) error {
	q := `PRAGMA analysis_limit=400; PRAGMA optimize;`
	if all {
		q = `PRAGMA analysis_limit=400; PRAGMA optimize=0x10002;`
	}
	_, err := s.db.Exec(q)
	return err
}

func (s *Store) addColumnIfMissing(table, column, decl string) error {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil // already present
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, decl))
	return err
}

func (s *Store) Close() error { return s.db.Close() }

// InsertResult records one check outcome without a warning — the common case
// and the test shorthand. The pipeline uses InsertResultFull.
func (s *Store) InsertResult(site, monitor string, at time.Time, ok bool, latency time.Duration, msg string) error {
	return s.InsertResultFull(site, monitor, at, ok, false, latency, msg)
}

// InsertResultFull also records the warning flag: an ok result whose
// condition is worth surfacing (a TLS certificate nearing expiry).
func (s *Store) InsertResultFull(site, monitor string, at time.Time, ok, warning bool, latency time.Duration, msg string) error {
	_, err := s.db.Exec(`INSERT INTO results (site, monitor, checked_at, ok, warning, latency_ms, message) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		site, monitor, at.UnixMilli(), boolToInt(ok), boolToInt(warning), latency.Milliseconds(), msg)
	return err
}

// RecentResults returns the last n results for (site, monitor), newest first.
func (s *Store) RecentResults(site, monitor string, n int) ([]ResultRow, error) {
	rows, err := s.db.Query(`SELECT checked_at, ok, warning, latency_ms, message FROM results
		WHERE site = ? AND monitor = ? ORDER BY checked_at DESC LIMIT ?`, site, monitor, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResults(rows)
}

// scanResults decodes rows of (checked_at, ok, warning, latency_ms, message).
func scanResults(rows *sql.Rows) ([]ResultRow, error) {
	var out []ResultRow
	for rows.Next() {
		var at, latency int64
		var ok, warning int
		var r ResultRow
		if err := rows.Scan(&at, &ok, &warning, &latency, &r.Message); err != nil {
			return nil, err
		}
		r.Time = time.UnixMilli(at)
		r.OK = ok == 1
		r.Warning = warning == 1
		r.Latency = time.Duration(latency) * time.Millisecond
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatencyPoint is one time-bucket of average latency, for the detail chart.
type LatencyPoint struct {
	T  time.Time
	MS float64
}

// LatencySeries returns average latency of successful checks for (site, monitor)
// since `since`, aggregated into fixed-width time buckets of bucketMs. Bucketing
// in SQL keeps the point count bounded no matter how wide the window is (a year
// of per-minute checks collapses to a few hundred points).
func (s *Store) LatencySeries(site, monitor string, since time.Time, bucketMs int64) ([]LatencyPoint, error) {
	if bucketMs < 1 {
		bucketMs = 1
	}
	rows, err := s.db.Query(`SELECT (checked_at/?)*? AS bucket, AVG(latency_ms)
		FROM results
		WHERE site = ? AND monitor = ? AND checked_at >= ? AND ok = 1
		GROUP BY bucket ORDER BY bucket`,
		bucketMs, bucketMs, site, monitor, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LatencyPoint
	for rows.Next() {
		var bucket int64
		var avg float64
		if err := rows.Scan(&bucket, &avg); err != nil {
			return nil, err
		}
		out = append(out, LatencyPoint{T: time.UnixMilli(bucket), MS: avg})
	}
	return out, rows.Err()
}

// FailedResults returns the failed checks of (site, monitor) since the given
// time, newest first. Used on wide detail windows, where listing the last N raw
// checks would only cover a few minutes: what matters over a month or a year is
// when it broke, and why.
func (s *Store) FailedResults(site, monitor string, since time.Time, limit int) ([]ResultRow, error) {
	rows, err := s.db.Query(`SELECT checked_at, ok, warning, latency_ms, message FROM results
		WHERE site = ? AND monitor = ? AND ok = 0 AND checked_at >= ?
		ORDER BY checked_at DESC LIMIT ?`, site, monitor, since.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResults(rows)
}

// LatestResult returns the newest result for (site, monitor). ok is false when
// no result exists yet.
func (s *Store) LatestResult(site, monitor string) (ResultRow, bool, error) {
	rows, err := s.RecentResults(site, monitor, 1)
	if err != nil || len(rows) == 0 {
		return ResultRow{}, false, err
	}
	return rows[0], true, nil
}

// UptimeSince returns the fraction of successful checks and the total count
// for (site, monitor) since the given time, maintenance windows left out.
func (s *Store) UptimeSince(site, monitor string, since time.Time) (float64, int, error) {
	var ok, total int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(ok),0), COUNT(*) FROM results WHERE site = ? AND monitor = ? AND checked_at >= ?`,
		site, monitor, since.UnixMilli()).Scan(&ok, &total); err != nil {
		return 0, 0, err
	}
	ok, total, err := s.excludeMaintenance(site, monitor, since, ok, total)
	if err != nil || total <= 0 {
		return 0, 0, err
	}
	return float64(ok) / float64(total), int(total), nil
}

// Sites returns the distinct sites present in results, sorted.
func (s *Store) Sites() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT site FROM results ORDER BY site`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, rows.Err()
}

func (s *Store) OpenIncident(site, monitor, reason string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO incidents (site, monitor, started_at, reason) VALUES (?, ?, ?, ?)`,
		site, monitor, at.UnixMilli(), reason)
	return err
}

func (s *Store) ResolveIncident(site, monitor string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE incidents SET resolved_at = ? WHERE site = ? AND monitor = ? AND resolved_at IS NULL`,
		at.UnixMilli(), site, monitor)
	return err
}

// CountOpenIncidents returns how many incidents are currently open (for the
// header alert indicator).
func (s *Store) CountOpenIncidents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL`).Scan(&n)
	return n, err
}

// CountDownNow returns the number of (site, monitor) whose most recent result
// (within the given window, to exclude retired probes) is a failure. Unlike
// open incidents, this catches a probe that is down right now even if it flaps
// below the failure threshold and never opens an incident.
func (s *Store) CountDownNow(within time.Duration) (int, error) {
	cutoff := time.Now().Add(-within).UnixMilli()
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM (
		SELECT ok, ROW_NUMBER() OVER (PARTITION BY site, monitor ORDER BY checked_at DESC) rn
		FROM results WHERE checked_at > ?
	) WHERE rn = 1 AND ok = 0`, cutoff).Scan(&n)
	return n, err
}

// DownNow lists the (site, monitor) pairs CountDownNow counts, for a caller
// that must filter them (a scoped user's header indicator).
func (s *Store) DownNow(within time.Duration) ([]Target, error) {
	cutoff := time.Now().Add(-within).UnixMilli()
	rows, err := s.db.Query(`SELECT site, monitor FROM (
		SELECT site, monitor, ok, ROW_NUMBER() OVER (PARTITION BY site, monitor ORDER BY checked_at DESC) rn
		FROM results WHERE checked_at > ?
	) WHERE rn = 1 AND ok = 0`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		if err := rows.Scan(&t.Site, &t.Monitor); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) HasOpenIncident(site, monitor string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM incidents WHERE site = ? AND monitor = ? AND resolved_at IS NULL`,
		site, monitor).Scan(&n)
	return n > 0, err
}

// OpenIncidentStart returns the start time of the open incident for (site,
// monitor); ok is false when none is open. Used to restore an alert's downSince
// across restarts so the outage duration is measured from the real start.
func (s *Store) OpenIncidentStart(site, monitor string) (time.Time, bool, error) {
	var startedAt int64
	err := s.db.QueryRow(`SELECT started_at FROM incidents
		WHERE site = ? AND monitor = ? AND resolved_at IS NULL
		ORDER BY started_at DESC LIMIT 1`, site, monitor).Scan(&startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.UnixMilli(startedAt), true, nil
}

// Incidents returns the most recent incidents across all sites, newest first.
func (s *Store) Incidents(limit int) ([]Incident, error) {
	return s.scanIncidents(s.db.Query(`SELECT id, site, monitor, started_at, resolved_at, reason FROM incidents
		ORDER BY started_at DESC LIMIT ?`, limit))
}

// MonitorIncidents returns recent incidents for one (site, monitor), newest first.
func (s *Store) MonitorIncidents(site, monitor string, limit int) ([]Incident, error) {
	return s.scanIncidents(s.db.Query(`SELECT id, site, monitor, started_at, resolved_at, reason FROM incidents
		WHERE site = ? AND monitor = ? ORDER BY started_at DESC LIMIT ?`, site, monitor, limit))
}

func (s *Store) scanIncidents(rows *sql.Rows, queryErr error) ([]Incident, error) {
	if queryErr != nil {
		return nil, queryErr
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var inc Incident
		var started int64
		var resolved sql.NullInt64
		if err := rows.Scan(&inc.ID, &inc.Site, &inc.Monitor, &started, &resolved, &inc.Reason); err != nil {
			return nil, err
		}
		inc.StartedAt = time.UnixMilli(started)
		if resolved.Valid {
			inc.ResolvedAt = time.UnixMilli(resolved.Int64)
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

// Prune enforces the retention windows. Open incidents are always kept; the
// cutoffs are independent so stats and the legal alert history can be retained
// for different durations.
//
// Raw ok=1 rows are trimmed at successBefore, earlier than the rest: past a
// few weeks they serve no view (wide windows read the rollup, the errors table
// reads failures) while making up nearly all of the database. Raw failures —
// the SLA evidence — live until resultsBefore. Callers that don't split pass
// successBefore == resultsBefore.
//
// None of the SLA arithmetic depends on the trimmed rows: uptime over any
// window comes from the rollup's exact ok_count/total counters, which are kept
// as long as the LONGEST evidence window (stats or incidents, never less than
// a year).
func (s *Store) Prune(successBefore, resultsBefore, incidentsBefore time.Time) error {
	if err := s.pruneBatched(`DELETE FROM results WHERE rowid IN
		(SELECT rowid FROM results WHERE ok = 1 AND checked_at < ? LIMIT ?)`, successBefore.UnixMilli()); err != nil {
		return err
	}
	if err := s.pruneBatched(`DELETE FROM results WHERE rowid IN
		(SELECT rowid FROM results WHERE checked_at < ? LIMIT ?)`, resultsBefore.UnixMilli()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM timings WHERE measured_at < ?`, resultsBefore.UnixMilli()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM vitals WHERE measured_at < ?`, resultsBefore.UnixMilli()); err != nil {
		return err
	}
	rollupBefore := resultsBefore
	if incidentsBefore.Before(rollupBefore) {
		rollupBefore = incidentsBefore
	}
	if y := time.Now().AddDate(-1, 0, 0); rollupBefore.After(y) {
		rollupBefore = y
	}
	if _, err := s.db.Exec(`DELETE FROM stats_hourly WHERE bucket < ?`, rollupBefore.UnixMilli()); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM incidents WHERE resolved_at IS NOT NULL AND resolved_at < ?`,
		incidentsBefore.UnixMilli()); err != nil {
		return err
	}
	// A window outlives the raw results it excluded: the rollup was built
	// without them, and the page still lists the window next to the uptime.
	if _, err := s.db.Exec(`DELETE FROM maintenance WHERE ends_at < ? AND announced = 1`, rollupBefore.UnixMilli()); err != nil {
		return err
	}
	// Hand freed pages back to the filesystem (a no-op until auto_vacuum is
	// active) and keep the -wal file from growing past one checkpoint.
	if _, err := s.db.Exec(`PRAGMA incremental_vacuum`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	return s.optimize(false)
}

// pruneBatch bounds one deletion slice: large enough to make progress, small
// enough that the write lock is released often.
const pruneBatch = 20000

// pruneBatched deletes matching rows in slices of pruneBatch, each its own
// statement, so inserts and dashboard reads queued on the single connection
// get a turn between slices — dropping a year of history no longer freezes the
// node for the whole transaction. Old rows sit at low rowids (insert order
// tracks time), so each slice's scan finds its batch near the start of the
// table rather than walking all of it.
func (s *Store) pruneBatched(query string, cutoff int64) error {
	for {
		res, err := s.db.Exec(query, cutoff, pruneBatch)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n < pruneBatch {
			return nil
		}
	}
}

// Backup writes a consistent, compacted copy of the database to path using
// VACUUM INTO: safe while the node is running (unlike copying the .db file,
// which silently misses the WAL), and the copy comes out defragmented. Fails
// if path already exists — it never clobbers a previous backup.
func (s *Store) Backup(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

// withTx runs fn inside a transaction: commit on success, rollback on error, so
// a multi-statement mutation never leaves a half-applied state.
func (s *Store) withTx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
