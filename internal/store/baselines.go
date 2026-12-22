package store

import (
	"database/sql"
	"errors"
	"time"
)

// perfSchema holds the web-performance drift detection: one reference per
// (site, monitor), learned from a 24h observation of its timings, and the
// drift thresholds a client may tune (per group, or per probe).
const perfSchema = `
CREATE TABLE IF NOT EXISTS perf_baselines (
    site            TEXT    NOT NULL,
    monitor         TEXT    NOT NULL,
    signature       TEXT    NOT NULL DEFAULT '',  -- what was measured (url, cache_bust): a change restarts the observation
    started_at      INTEGER NOT NULL,             -- observation start, unix ms
    computed_at     INTEGER NOT NULL DEFAULT 0,   -- 0 while still observing
    samples         INTEGER NOT NULL DEFAULT 0,
    cache_class     TEXT    NOT NULL DEFAULT '',  -- the cache state the reference was measured in
    dns_us          INTEGER NOT NULL DEFAULT 0,   -- medians over the observation
    connect_us      INTEGER NOT NULL DEFAULT 0,
    tls_us          INTEGER NOT NULL DEFAULT 0,
    server_us       INTEGER NOT NULL DEFAULT 0,
    transfer_us     INTEGER NOT NULL DEFAULT 0,
    total_us        INTEGER NOT NULL DEFAULT 0,
    server_noise_us INTEGER NOT NULL DEFAULT 0,   -- p90 - p50 of the server time: the measurement's own noise
    drifting        INTEGER NOT NULL DEFAULT 0,   -- a drift warning is open (survives restarts: no duplicate)
    reset_by        TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (site, monitor)
);
-- The admin-tuned drift parameters: a single row; 0 / '' = the default.
CREATE TABLE IF NOT EXISTS perf_params (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    default_drift INTEGER NOT NULL DEFAULT 0,
    observation   TEXT    NOT NULL DEFAULT '',
    min_samples   INTEGER NOT NULL DEFAULT 0,
    recent        TEXT    NOT NULL DEFAULT '',
    min_recent    INTEGER NOT NULL DEFAULT 0,
    min_floor     TEXT    NOT NULL DEFAULT '',
    clear_pct     INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS perf_drift (
    scope      TEXT    NOT NULL,                  -- group | probe
    key        TEXT    NOT NULL,                  -- "category/group" | probe name
    pct        INTEGER NOT NULL,
    updated_by TEXT    NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (scope, key)
);
`

// PerfBaseline is a (site, monitor)'s learned reference. Zero ComputedAt means
// the observation is still running.
type PerfBaseline struct {
	Site, Monitor                              string
	Signature                                  string
	StartedAt                                  time.Time
	ComputedAt                                 time.Time
	Samples                                    int
	CacheClass                                 string
	DNS, Connect, TLS, Server, Transfer, Total time.Duration
	ServerNoise                                time.Duration
	Drifting                                   bool
	ResetBy                                    string
}

// Observing reports whether the reference is still being learned.
func (b PerfBaseline) Observing() bool { return b.ComputedAt.IsZero() }

const baselineCols = `site, monitor, signature, started_at, computed_at, samples, cache_class,
	dns_us, connect_us, tls_us, server_us, transfer_us, total_us, server_noise_us, drifting, reset_by`

func scanBaseline(sc interface{ Scan(...any) error }) (PerfBaseline, error) {
	var b PerfBaseline
	var started, computed, dns, conn, tlsUS, server, transfer, total, noise int64
	err := sc.Scan(&b.Site, &b.Monitor, &b.Signature, &started, &computed, &b.Samples, &b.CacheClass,
		&dns, &conn, &tlsUS, &server, &transfer, &total, &noise, &b.Drifting, &b.ResetBy)
	us := func(v int64) time.Duration { return time.Duration(v) * time.Microsecond }
	b.StartedAt = time.UnixMilli(started)
	if computed != 0 {
		b.ComputedAt = time.UnixMilli(computed)
	}
	b.DNS, b.Connect, b.TLS, b.Server, b.Transfer, b.Total = us(dns), us(conn), us(tlsUS), us(server), us(transfer), us(total)
	b.ServerNoise = us(noise)
	return b, err
}

// GetBaseline returns a (site, monitor)'s reference, if one exists.
func (s *Store) GetBaseline(site, monitor string) (PerfBaseline, bool, error) {
	b, err := scanBaseline(s.db.QueryRow(`SELECT `+baselineCols+` FROM perf_baselines
		WHERE site = ? AND monitor = ?`, site, monitor))
	if errors.Is(err, sql.ErrNoRows) {
		return PerfBaseline{}, false, nil
	}
	if err != nil {
		return PerfBaseline{}, false, err
	}
	return b, true, nil
}

// MonitorBaselines returns a probe's references on every node, by site.
func (s *Store) MonitorBaselines(monitor string) ([]PerfBaseline, error) {
	rows, err := s.db.Query(`SELECT `+baselineCols+` FROM perf_baselines WHERE monitor = ? ORDER BY site`, monitor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PerfBaseline
	for rows.Next() {
		b, err := scanBaseline(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// StartObservation (re)starts a (site, monitor)'s observation: the learned
// reference and any open drift state are dropped.
func (s *Store) StartObservation(site, monitor, signature string, at time.Time, by string) error {
	_, err := s.db.Exec(`INSERT INTO perf_baselines (site, monitor, signature, started_at, reset_by)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(site, monitor) DO UPDATE SET signature = excluded.signature,
			started_at = excluded.started_at, computed_at = 0, samples = 0, cache_class = '',
			dns_us = 0, connect_us = 0, tls_us = 0, server_us = 0, transfer_us = 0, total_us = 0,
			server_noise_us = 0, drifting = 0, reset_by = excluded.reset_by`,
		site, monitor, signature, at.UnixMilli(), by)
	return err
}

// ResetMonitorBaselines restarts the observation of a probe on every node.
func (s *Store) ResetMonitorBaselines(monitor string, at time.Time, by string) error {
	_, err := s.db.Exec(`UPDATE perf_baselines SET started_at = ?, computed_at = 0, samples = 0,
		cache_class = '', dns_us = 0, connect_us = 0, tls_us = 0, server_us = 0, transfer_us = 0,
		total_us = 0, server_noise_us = 0, drifting = 0, reset_by = ? WHERE monitor = ?`,
		at.UnixMilli(), by, monitor)
	return err
}

// SaveBaseline stores a computed reference (the observation is over).
func (s *Store) SaveBaseline(b PerfBaseline) error {
	return oneRow(s.db.Exec(`UPDATE perf_baselines SET computed_at = ?, samples = ?, cache_class = ?,
		dns_us = ?, connect_us = ?, tls_us = ?, server_us = ?, transfer_us = ?, total_us = ?,
		server_noise_us = ?, drifting = 0 WHERE site = ? AND monitor = ?`,
		b.ComputedAt.UnixMilli(), b.Samples, b.CacheClass,
		b.DNS.Microseconds(), b.Connect.Microseconds(), b.TLS.Microseconds(), b.Server.Microseconds(),
		b.Transfer.Microseconds(), b.Total.Microseconds(), b.ServerNoise.Microseconds(),
		b.Site, b.Monitor))
}

// SetDrifting records whether a drift warning is open for (site, monitor).
func (s *Store) SetDrifting(site, monitor string, on bool) error {
	return oneRow(s.db.Exec(`UPDATE perf_baselines SET drifting = ? WHERE site = ? AND monitor = ?`,
		boolToInt(on), site, monitor))
}

// PerfDrift is a tuned drift threshold: for a "category/group" or one probe.
type PerfDrift struct {
	Scope, Key string // "group" | "probe"
	Pct        int
	UpdatedBy  string
	UpdatedAt  time.Time
}

// GetPerfDrift returns the threshold set for a scope and key, if any.
func (s *Store) GetPerfDrift(scope, key string) (PerfDrift, bool, error) {
	d := PerfDrift{Scope: scope, Key: key}
	var at int64
	err := s.db.QueryRow(`SELECT pct, updated_by, updated_at FROM perf_drift WHERE scope = ? AND key = ?`,
		scope, key).Scan(&d.Pct, &d.UpdatedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return PerfDrift{}, false, nil
	}
	if err != nil {
		return PerfDrift{}, false, err
	}
	d.UpdatedAt = time.UnixMilli(at)
	return d, true, nil
}

// SetPerfDrift sets (pct > 0) or clears (pct == 0) a drift threshold.
func (s *Store) SetPerfDrift(d PerfDrift) error {
	if d.Pct <= 0 {
		_, err := s.db.Exec(`DELETE FROM perf_drift WHERE scope = ? AND key = ?`, d.Scope, d.Key)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO perf_drift (scope, key, pct, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(scope, key) DO UPDATE SET pct = excluded.pct, updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		d.Scope, d.Key, d.Pct, d.UpdatedBy, d.UpdatedAt.UnixMilli())
	return err
}

// PerfParams are the stored drift parameters; zero fields mean "the default"
// (perf.Defaults fills them). MinFloor is nil when unset: 0 is a valid floor.
type PerfParams struct {
	DefaultDrift int
	Observation  time.Duration
	MinSamples   int
	Recent       time.Duration
	MinRecent    int
	MinFloor     time.Duration // -1 when unset
	ClearPct     int
}

func parseDur(s string, unset time.Duration) time.Duration {
	if s == "" {
		return unset
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return unset
	}
	return d
}

func (s *Store) GetPerfParams() (PerfParams, error) {
	var p PerfParams
	var obs, recent, floor string
	err := s.db.QueryRow(`SELECT default_drift, observation, min_samples, recent, min_recent, min_floor, clear_pct
		FROM perf_params WHERE id = 1`).Scan(&p.DefaultDrift, &obs, &p.MinSamples, &recent, &p.MinRecent, &floor, &p.ClearPct)
	if errors.Is(err, sql.ErrNoRows) {
		return PerfParams{MinFloor: -1}, nil
	}
	if err != nil {
		return PerfParams{}, err
	}
	p.Observation, p.Recent, p.MinFloor = parseDur(obs, 0), parseDur(recent, 0), parseDur(floor, -1)
	return p, nil
}

func (s *Store) SavePerfParams(p PerfParams) error {
	floor := ""
	if p.MinFloor >= 0 {
		floor = p.MinFloor.String()
	}
	dur := func(d time.Duration) string {
		if d <= 0 {
			return ""
		}
		return d.String()
	}
	_, err := s.db.Exec(`INSERT INTO perf_params (id, default_drift, observation, min_samples, recent, min_recent, min_floor, clear_pct)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET default_drift = excluded.default_drift, observation = excluded.observation,
			min_samples = excluded.min_samples, recent = excluded.recent, min_recent = excluded.min_recent,
			min_floor = excluded.min_floor, clear_pct = excluded.clear_pct`,
		p.DefaultDrift, dur(p.Observation), p.MinSamples, dur(p.Recent), p.MinRecent, floor, p.ClearPct)
	return err
}

// ListPerfDrift returns every tuned threshold, groups first.
func (s *Store) ListPerfDrift() ([]PerfDrift, error) {
	rows, err := s.db.Query(`SELECT scope, key, pct, updated_by, updated_at FROM perf_drift ORDER BY scope, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PerfDrift
	for rows.Next() {
		var d PerfDrift
		var at int64
		if err := rows.Scan(&d.Scope, &d.Key, &d.Pct, &d.UpdatedBy, &at); err != nil {
			return nil, err
		}
		d.UpdatedAt = time.UnixMilli(at)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListBaselines returns every reference, by monitor then site.
func (s *Store) ListBaselines() ([]PerfBaseline, error) {
	rows, err := s.db.Query(`SELECT ` + baselineCols + ` FROM perf_baselines ORDER BY monitor, site`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PerfBaseline
	for rows.Next() {
		b, err := scanBaseline(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
