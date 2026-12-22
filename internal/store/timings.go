package store

import (
	"database/sql"
	"errors"
	"time"
)

// timingsSchema holds the detailed web-performance measurements of http probes
// with `timings` set. Kept apart from results on purpose: results is the big,
// hot table, and a sample here is a different thing (a cold full-page fetch
// every few minutes, never an availability verdict). Durations are stored in
// microseconds.
const timingsSchema = `
CREATE TABLE IF NOT EXISTS timings (
    id          INTEGER PRIMARY KEY,
    site        TEXT    NOT NULL,
    monitor     TEXT    NOT NULL,
    measured_at INTEGER NOT NULL,
    status      INTEGER NOT NULL DEFAULT 0,
    proto       TEXT    NOT NULL DEFAULT '',
    dns_us      INTEGER NOT NULL DEFAULT 0,
    connect_us  INTEGER NOT NULL DEFAULT 0,
    tls_us      INTEGER NOT NULL DEFAULT 0,
    server_us   INTEGER NOT NULL DEFAULT 0,
    transfer_us INTEGER NOT NULL DEFAULT 0,
    total_us    INTEGER NOT NULL DEFAULT 0,
    bytes       INTEGER NOT NULL DEFAULT 0,
    redirects   INTEGER NOT NULL DEFAULT 0,
    cache       TEXT    NOT NULL DEFAULT '',
    error       TEXT    NOT NULL DEFAULT ''
);
-- Unique: a hub re-polling an agent (or restarting) sees the same latest
-- sample again; INSERT OR IGNORE makes ingesting it idempotent.
CREATE UNIQUE INDEX IF NOT EXISTS idx_timings ON timings(site, monitor, measured_at);
`

// TimingRow is one stored measurement (see check.Timing for the phases).
type TimingRow struct {
	Time                                       time.Time
	Status                                     int
	Proto                                      string
	DNS, Connect, TLS, Server, Transfer, Total time.Duration
	Bytes                                      int64
	Redirects                                  int
	Cache                                      string
	Error                                      string
}

func (s *Store) InsertTiming(site, monitor string, t TimingRow) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO timings (site, monitor, measured_at, status, proto,
		dns_us, connect_us, tls_us, server_us, transfer_us, total_us, bytes, redirects, cache, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		site, monitor, t.Time.UnixMilli(), t.Status, t.Proto,
		t.DNS.Microseconds(), t.Connect.Microseconds(), t.TLS.Microseconds(),
		t.Server.Microseconds(), t.Transfer.Microseconds(), t.Total.Microseconds(),
		t.Bytes, t.Redirects, t.Cache, t.Error)
	return err
}

const timingCols = `measured_at, status, proto, dns_us, connect_us, tls_us, server_us,
	transfer_us, total_us, bytes, redirects, cache, error`

func scanTiming(sc interface{ Scan(...any) error }) (TimingRow, error) {
	var t TimingRow
	var at, dns, conn, tlsUS, server, transfer, total int64
	err := sc.Scan(&at, &t.Status, &t.Proto, &dns, &conn, &tlsUS, &server, &transfer, &total,
		&t.Bytes, &t.Redirects, &t.Cache, &t.Error)
	us := func(v int64) time.Duration { return time.Duration(v) * time.Microsecond }
	t.Time = time.UnixMilli(at)
	t.DNS, t.Connect, t.TLS, t.Server, t.Transfer, t.Total = us(dns), us(conn), us(tlsUS), us(server), us(transfer), us(total)
	return t, err
}

// TimingsSince returns a (site, monitor)'s measurements from since on, oldest
// first. At one sample per 15 minutes a year is ~35k rows: small enough to
// aggregate in Go.
func (s *Store) TimingsSince(site, monitor string, since time.Time) ([]TimingRow, error) {
	rows, err := s.db.Query(`SELECT `+timingCols+` FROM timings
		WHERE site = ? AND monitor = ? AND measured_at >= ? ORDER BY measured_at`,
		site, monitor, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimingRow
	for rows.Next() {
		t, err := scanTiming(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LatestTiming returns a (site, monitor)'s most recent measurement, if any —
// what an agent reports to its hub.
func (s *Store) LatestTiming(site, monitor string) (TimingRow, bool, error) {
	t, err := scanTiming(s.db.QueryRow(`SELECT `+timingCols+` FROM timings
		WHERE site = ? AND monitor = ? ORDER BY measured_at DESC LIMIT 1`, site, monitor))
	if errors.Is(err, sql.ErrNoRows) {
		return TimingRow{}, false, nil
	}
	if err != nil {
		return TimingRow{}, false, err
	}
	return t, true, nil
}
