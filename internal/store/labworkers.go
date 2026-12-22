package store

import "time"

// Lab workers (the pagespeed project) poll for the pages to measure. With
// several of them, each page belongs to one worker: its CPU is the yardstick
// of the 4x slowdown, so a page measured by two machines would have two
// incomparable series. The hub assigns pages and remembers it here.
const labWorkersSchema = `
CREATE TABLE IF NOT EXISTS vitals_workers (
    name       TEXT    PRIMARY KEY,           -- the worker's name, as its results are filed (vitals.site)
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL               -- last poll for targets
);
CREATE TABLE IF NOT EXISTS vitals_assign (
    monitor     TEXT    PRIMARY KEY,
    worker      TEXT    NOT NULL,
    assigned_at INTEGER NOT NULL,
    reason      TEXT    NOT NULL DEFAULT ''   -- why it went there: history, least loaded, previous worker gone
);
`

// LabWorker is a worker as last seen polling.
type LabWorker struct {
	Name                string
	FirstSeen, LastSeen time.Time
}

// VitalsAssignment is the worker a page belongs to.
type VitalsAssignment struct {
	Monitor, Worker, Reason string
	At                      time.Time
}

// TouchLabWorker records a worker's poll.
func (s *Store) TouchLabWorker(name string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO vitals_workers (name, first_seen, last_seen) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET last_seen = excluded.last_seen`, name, at.UnixMilli(), at.UnixMilli())
	return err
}

func (s *Store) ListLabWorkers() ([]LabWorker, error) {
	rows, err := s.db.Query(`SELECT name, first_seen, last_seen FROM vitals_workers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LabWorker
	for rows.Next() {
		var w LabWorker
		var first, last int64
		if err := rows.Scan(&w.Name, &first, &last); err != nil {
			return nil, err
		}
		w.FirstSeen, w.LastSeen = time.UnixMilli(first), time.UnixMilli(last)
		out = append(out, w)
	}
	return out, rows.Err()
}

// DeleteLabWorker forgets a retired worker; its pages are reassigned at the
// next poll of another worker.
func (s *Store) DeleteLabWorker(name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM vitals_workers WHERE name = ?`, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM vitals_assign WHERE worker = ?`, name); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) VitalsAssignments() (map[string]VitalsAssignment, error) {
	rows, err := s.db.Query(`SELECT monitor, worker, assigned_at, reason FROM vitals_assign`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]VitalsAssignment{}
	for rows.Next() {
		var a VitalsAssignment
		var at int64
		if err := rows.Scan(&a.Monitor, &a.Worker, &at, &a.Reason); err != nil {
			return nil, err
		}
		a.At = time.UnixMilli(at)
		out[a.Monitor] = a
	}
	return out, rows.Err()
}

func (s *Store) AssignVitals(a VitalsAssignment) error {
	_, err := s.db.Exec(`INSERT INTO vitals_assign (monitor, worker, assigned_at, reason) VALUES (?, ?, ?, ?)
		ON CONFLICT(monitor) DO UPDATE SET worker = excluded.worker, assigned_at = excluded.assigned_at,
		reason = excluded.reason`, a.Monitor, a.Worker, a.At.UnixMilli(), a.Reason)
	return err
}

// VitalsRun is when a page was measured, by whom, and how long it took.
type VitalsRun struct {
	Site string
	At   time.Time
	Took time.Duration // 0 when the worker did not say (before pagespeed 0.4)
	OK   bool
}

// VitalsRunsSince returns, per monitor, its lab measurements from since on,
// oldest first — the material of the workers' load and the pages' lateness.
func (s *Store) VitalsRunsSince(since time.Time) (map[string][]VitalsRun, error) {
	rows, err := s.db.Query(`SELECT monitor, site, measured_at, took_ms, error = '' AND lcp_ms > 0 FROM vitals
		WHERE measured_at >= ? ORDER BY measured_at`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]VitalsRun{}
	for rows.Next() {
		var m string
		var r VitalsRun
		var at, took int64
		if err := rows.Scan(&m, &r.Site, &at, &took, &r.OK); err != nil {
			return nil, err
		}
		r.At, r.Took = time.UnixMilli(at), time.Duration(took)*time.Millisecond
		out[m] = append(out[m], r)
	}
	return out, rows.Err()
}

// LastVitalsBySite returns, per monitor and site, when it was last measured.
func (s *Store) LastVitalsBySite() (map[string]map[string]time.Time, error) {
	rows, err := s.db.Query(`SELECT monitor, site, MAX(measured_at) FROM vitals GROUP BY monitor, site`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]time.Time{}
	for rows.Next() {
		var m, site string
		var at int64
		if err := rows.Scan(&m, &site, &at); err != nil {
			return nil, err
		}
		if out[m] == nil {
			out[m] = map[string]time.Time{}
		}
		out[m][site] = time.UnixMilli(at)
	}
	return out, rows.Err()
}
