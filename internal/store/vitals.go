package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// vitalsSchema holds the Core Web Vitals the external lab worker reports (the
// pagespeed project: a real browser, throttled like Lighthouse's mobile
// profile), and the per-page state of their drift detection. Site is the
// worker's name ("lab"), so a second worker would keep its own series.
const vitalsSchema = `
CREATE TABLE IF NOT EXISTS vitals (
    id            INTEGER PRIMARY KEY,
    site          TEXT    NOT NULL,
    monitor       TEXT    NOT NULL,
    profile       TEXT    NOT NULL DEFAULT 'mobile',
    measured_at   INTEGER NOT NULL,
    runs          INTEGER NOT NULL DEFAULT 0,      -- browser runs the medians are taken over
    lcp_ms        INTEGER NOT NULL DEFAULT 0,
    lcp_spread_ms INTEGER NOT NULL DEFAULT 0,      -- max - min LCP across the runs
    cls           REAL    NOT NULL DEFAULT 0,
    fcp_ms        INTEGER NOT NULL DEFAULT 0,
    ttfb_ms       INTEGER NOT NULL DEFAULT 0,
    page_bytes    INTEGER NOT NULL DEFAULT 0,      -- everything transferred
    requests      INTEGER NOT NULL DEFAULT 0,
    image_bytes   INTEGER NOT NULL DEFAULT 0,
    images        INTEGER NOT NULL DEFAULT 0,
    largest_image TEXT    NOT NULL DEFAULT '',     -- URL of the heaviest image
    largest_bytes INTEGER NOT NULL DEFAULT 0,
    no_dims       INTEGER NOT NULL DEFAULT 0,      -- visible <img> without width/height attributes
    no_dims_list  TEXT    NOT NULL DEFAULT '',     -- their sources, one per line (capped)
    error         TEXT    NOT NULL DEFAULT '',
    took_ms       INTEGER NOT NULL DEFAULT 0       -- the worker's time on it (all runs); 0 = not reported
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_vitals ON vitals(site, monitor, profile, measured_at);
CREATE TABLE IF NOT EXISTS vitals_state (
    site        TEXT    NOT NULL,
    monitor     TEXT    NOT NULL,
    profile     TEXT    NOT NULL,
    signature   TEXT    NOT NULL DEFAULT '',  -- the measured URL: a change restarts the observation
    started_at  INTEGER NOT NULL,
    computed_at INTEGER NOT NULL DEFAULT 0,   -- 0 while observing
    samples     INTEGER NOT NULL DEFAULT 0,
    lcp_ms      INTEGER NOT NULL DEFAULT 0,   -- reference medians
    lcp_noise   INTEGER NOT NULL DEFAULT 0,   -- p90 - p50 of the LCP
    cls         REAL    NOT NULL DEFAULT 0,
    page_bytes  INTEGER NOT NULL DEFAULT 0,
    no_dims     INTEGER NOT NULL DEFAULT 0,
    alerts      TEXT    NOT NULL DEFAULT '',  -- open warnings, comma-separated kinds
    reset_by    TEXT    NOT NULL DEFAULT '',
    reported_at INTEGER NOT NULL DEFAULT 0,   -- when the learned reference was announced; 0 = not yet
    PRIMARY KEY (site, monitor, profile)
);
`

// VitalsRow is one lab measurement (medians over its runs).
type VitalsRow struct {
	Site, Monitor, Profile string
	Time                   time.Time
	Runs                   int
	LCP, LCPSpread         time.Duration
	CLS                    float64
	FCP, TTFB              time.Duration
	PageBytes              int64
	Requests               int
	ImageBytes             int64
	Images                 int
	LargestImage           string
	LargestBytes           int64
	NoDims                 int
	NoDimsList             []string
	Error                  string
	Took                   time.Duration // the worker's time on this measurement, all runs
}

func (s *Store) InsertVitals(v VitalsRow) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO vitals (site, monitor, profile, measured_at, runs, lcp_ms,
		lcp_spread_ms, cls, fcp_ms, ttfb_ms, page_bytes, requests, image_bytes, images, largest_image,
		largest_bytes, no_dims, no_dims_list, error, took_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.Site, v.Monitor, v.Profile, v.Time.UnixMilli(), v.Runs, v.LCP.Milliseconds(), v.LCPSpread.Milliseconds(),
		v.CLS, v.FCP.Milliseconds(), v.TTFB.Milliseconds(), v.PageBytes, v.Requests, v.ImageBytes, v.Images,
		v.LargestImage, v.LargestBytes, v.NoDims, strings.Join(v.NoDimsList, "\n"), v.Error, v.Took.Milliseconds())
	return err
}

const vitalsCols = `site, monitor, profile, measured_at, runs, lcp_ms, lcp_spread_ms, cls, fcp_ms, ttfb_ms,
	page_bytes, requests, image_bytes, images, largest_image, largest_bytes, no_dims, no_dims_list, error, took_ms`

func scanVitals(sc interface{ Scan(...any) error }) (VitalsRow, error) {
	var v VitalsRow
	var at, lcp, spread, fcp, ttfb, took int64
	var list string
	err := sc.Scan(&v.Site, &v.Monitor, &v.Profile, &at, &v.Runs, &lcp, &spread, &v.CLS, &fcp, &ttfb,
		&v.PageBytes, &v.Requests, &v.ImageBytes, &v.Images, &v.LargestImage, &v.LargestBytes, &v.NoDims, &list, &v.Error, &took)
	ms := func(x int64) time.Duration { return time.Duration(x) * time.Millisecond }
	v.Time, v.LCP, v.LCPSpread, v.FCP, v.TTFB, v.Took = time.UnixMilli(at), ms(lcp), ms(spread), ms(fcp), ms(ttfb), ms(took)
	if list != "" {
		v.NoDimsList = strings.Split(list, "\n")
	}
	return v, err
}

// VitalsSince returns a page's lab measurements from since on, oldest first.
func (s *Store) VitalsSince(site, monitor, profile string, since time.Time) ([]VitalsRow, error) {
	rows, err := s.db.Query(`SELECT `+vitalsCols+` FROM vitals WHERE site = ? AND monitor = ? AND profile = ?
		AND measured_at >= ? ORDER BY measured_at`, site, monitor, profile, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VitalsRow
	for rows.Next() {
		v, err := scanVitals(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// LatestVitals returns the newest measurement of a monitor (any site/profile).
func (s *Store) LatestVitals(monitor string) (VitalsRow, bool, error) {
	v, err := scanVitals(s.db.QueryRow(`SELECT `+vitalsCols+` FROM vitals WHERE monitor = ?
		ORDER BY measured_at DESC LIMIT 1`, monitor))
	if errors.Is(err, sql.ErrNoRows) {
		return VitalsRow{}, false, nil
	}
	if err != nil {
		return VitalsRow{}, false, err
	}
	return v, true, nil
}

// VitalsState is a page's drift reference and open warnings.
type VitalsState struct {
	Site, Monitor, Profile string
	Signature              string
	StartedAt, ComputedAt  time.Time
	Samples                int
	LCP, LCPNoise          time.Duration
	CLS                    float64
	PageBytes              int64
	NoDims                 int
	Alerts                 []string
	ResetBy                string
	ReportedAt             time.Time // the learned reference was announced; zero = not yet
}

// Observing reports whether the reference is still being learned.
func (v VitalsState) Observing() bool { return v.ComputedAt.IsZero() }

// HasAlert reports whether a warning of that kind is open.
func (v VitalsState) HasAlert(kind string) bool {
	for _, a := range v.Alerts {
		if a == kind {
			return true
		}
	}
	return false
}

func (s *Store) GetVitalsState(site, monitor, profile string) (VitalsState, bool, error) {
	var v VitalsState
	var started, computed, lcp, noise, reported int64
	var alerts string
	err := s.db.QueryRow(`SELECT site, monitor, profile, signature, started_at, computed_at, samples, lcp_ms,
		lcp_noise, cls, page_bytes, no_dims, alerts, reset_by, reported_at FROM vitals_state
		WHERE site = ? AND monitor = ? AND profile = ?`, site, monitor, profile).Scan(&v.Site, &v.Monitor,
		&v.Profile, &v.Signature, &started, &computed, &v.Samples, &lcp, &noise, &v.CLS, &v.PageBytes,
		&v.NoDims, &alerts, &v.ResetBy, &reported)
	if errors.Is(err, sql.ErrNoRows) {
		return VitalsState{}, false, nil
	}
	if err != nil {
		return VitalsState{}, false, err
	}
	v.StartedAt = time.UnixMilli(started)
	if computed != 0 {
		v.ComputedAt = time.UnixMilli(computed)
	}
	if reported != 0 {
		v.ReportedAt = time.UnixMilli(reported)
	}
	v.LCP, v.LCPNoise = time.Duration(lcp)*time.Millisecond, time.Duration(noise)*time.Millisecond
	if alerts != "" {
		v.Alerts = strings.Split(alerts, ",")
	}
	return v, true, nil
}

// StartVitalsObservation (re)starts a page's observation, dropping its
// reference and open warnings.
func (s *Store) StartVitalsObservation(site, monitor, profile, signature string, at time.Time, by string) error {
	_, err := s.db.Exec(`INSERT INTO vitals_state (site, monitor, profile, signature, started_at, reset_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(site, monitor, profile) DO UPDATE SET signature = excluded.signature,
			started_at = excluded.started_at, computed_at = 0, samples = 0, lcp_ms = 0, lcp_noise = 0,
			cls = 0, page_bytes = 0, no_dims = 0, alerts = '', reset_by = excluded.reset_by, reported_at = 0`,
		site, monitor, profile, signature, at.UnixMilli(), by)
	return err
}

// SaveVitalsReference freezes the learned reference.
func (s *Store) SaveVitalsReference(v VitalsState) error {
	return oneRow(s.db.Exec(`UPDATE vitals_state SET computed_at = ?, samples = ?, lcp_ms = ?, lcp_noise = ?,
		cls = ?, page_bytes = ?, no_dims = ?, alerts = '', reported_at = 0 WHERE site = ? AND monitor = ? AND profile = ?`,
		v.ComputedAt.UnixMilli(), v.Samples, v.LCP.Milliseconds(), v.LCPNoise.Milliseconds(), v.CLS,
		v.PageBytes, v.NoDims, v.Site, v.Monitor, v.Profile))
}

// migrateVitalsReported adds reported_at to an older vitals_state. References
// learned before it existed count as announced, so an upgrade sends nothing.
func (s *Store) migrateVitalsReported() error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('vitals_state') WHERE name = 'reported_at'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	if err := s.addColumnIfMissing("vitals_state", "reported_at", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE vitals_state SET reported_at = computed_at WHERE computed_at != 0`)
	return err
}

// MarkVitalsReported records that a page's learned reference was announced.
func (s *Store) MarkVitalsReported(site, monitor, profile string, at time.Time) error {
	return oneRow(s.db.Exec(`UPDATE vitals_state SET reported_at = ? WHERE site = ? AND monitor = ? AND profile = ?`,
		at.UnixMilli(), site, monitor, profile))
}

// SetVitalsAlerts records the open warnings of a page.
func (s *Store) SetVitalsAlerts(site, monitor, profile string, alerts []string) error {
	return oneRow(s.db.Exec(`UPDATE vitals_state SET alerts = ? WHERE site = ? AND monitor = ? AND profile = ?`,
		strings.Join(alerts, ","), site, monitor, profile))
}

// MonitorVitalsStates returns a probe's vitals states (every worker/profile).
func (s *Store) MonitorVitalsStates(monitor string) ([]VitalsState, error) {
	rows, err := s.db.Query(`SELECT site, profile FROM vitals_state WHERE monitor = ? ORDER BY site, profile`, monitor)
	if err != nil {
		return nil, err
	}
	var keys [][2]string
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, k)
	}
	rows.Close()
	var out []VitalsState
	for _, k := range keys {
		v, ok, err := s.GetVitalsState(k[0], monitor, k[1])
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, v)
		}
	}
	return out, nil
}
