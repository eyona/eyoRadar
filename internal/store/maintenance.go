package store

import (
	"database/sql"
	"errors"
	"time"
)

// maintenanceSchema holds maintenance windows. A window covers a probe by name,
// on every node, over [started_at, ends_at): its checks keep running but alert
// nobody, and its results are left out of uptime and SLA. A window only ever
// starts now and ends now or later, so the past it covers never moves: what was
// excluded stays excluded, and the hourly rollup never needs a rebuild.
const maintenanceSchema = `
CREATE TABLE IF NOT EXISTS maintenance (
    id         INTEGER PRIMARY KEY,
    monitor    TEXT    NOT NULL,
    started_at INTEGER NOT NULL,
    ends_at    INTEGER NOT NULL,              -- moved by an extension or an early end
    created_by TEXT    NOT NULL,
    reason     TEXT    NOT NULL DEFAULT '',
    ended_by   TEXT    NOT NULL DEFAULT '',   -- who ended it early; '' = ran its course
    announced  INTEGER NOT NULL DEFAULT 0     -- its end was announced
);
CREATE INDEX IF NOT EXISTS idx_maintenance_monitor ON maintenance(monitor, started_at);
`

// Maintenance is one window.
type Maintenance struct {
	ID        int64
	Monitor   string
	Start     time.Time
	End       time.Time
	CreatedBy string
	Reason    string
	EndedBy   string
}

// Covers reports whether t falls inside the window.
func (m Maintenance) Covers(t time.Time) bool { return !t.Before(m.Start) && t.Before(m.End) }

// ErrMaintenanceActive refuses a second window over one already running.
var ErrMaintenanceActive = errors.New("a maintenance window is already running")

const maintenanceCols = `id, monitor, started_at, ends_at, created_by, reason, ended_by`

// StartMaintenance opens a window on monitor from at to end.
func (s *Store) StartMaintenance(monitor, by, reason string, at, end time.Time) (Maintenance, error) {
	m := Maintenance{Monitor: monitor, Start: at, End: end, CreatedBy: by, Reason: reason}
	err := s.withTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM maintenance WHERE monitor = ? AND started_at <= ? AND ends_at > ?`,
			monitor, at.UnixMilli(), at.UnixMilli()).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrMaintenanceActive
		}
		res, err := tx.Exec(`INSERT INTO maintenance (monitor, started_at, ends_at, created_by, reason) VALUES (?, ?, ?, ?, ?)`,
			monitor, at.UnixMilli(), end.UnixMilli(), by, reason)
		if err != nil {
			return err
		}
		m.ID, err = res.LastInsertId()
		return err
	})
	return m, err
}

// ActiveMaintenance returns the window running on monitor at t.
func (s *Store) ActiveMaintenance(monitor string, at time.Time) (Maintenance, bool, error) {
	ms, err := s.scanMaintenance(s.db.Query(`SELECT `+maintenanceCols+` FROM maintenance
		WHERE monitor = ? AND started_at <= ? AND ends_at > ? ORDER BY started_at DESC LIMIT 1`,
		monitor, at.UnixMilli(), at.UnixMilli()))
	if err != nil || len(ms) == 0 {
		return Maintenance{}, false, err
	}
	return ms[0], true, nil
}

// MaintenanceSince returns every window still running or ended after since,
// all probes: the alert engine's view, which must still cover results that
// reach the hub late from an agent.
func (s *Store) MaintenanceSince(since time.Time) ([]Maintenance, error) {
	return s.scanMaintenance(s.db.Query(`SELECT `+maintenanceCols+` FROM maintenance
		WHERE ends_at > ? ORDER BY started_at`, since.UnixMilli()))
}

// MaintenanceOverlapping returns monitor's windows that overlap [from, to),
// oldest first.
func (s *Store) MaintenanceOverlapping(monitor string, from, to time.Time) ([]Maintenance, error) {
	return s.scanMaintenance(s.db.Query(`SELECT `+maintenanceCols+` FROM maintenance
		WHERE monitor = ? AND started_at < ? AND ends_at > ? ORDER BY started_at`,
		monitor, to.UnixMilli(), from.UnixMilli()))
}

// SetMaintenanceEnd moves a running window's end, never into the past: an
// extension, or an early end (endedBy set) when end is now. A window that
// already ended is left alone, and ok is false.
func (s *Store) SetMaintenanceEnd(id int64, end time.Time, endedBy string, now time.Time) (bool, error) {
	if end.Before(now) {
		end = now
	}
	res, err := s.db.Exec(`UPDATE maintenance SET ends_at = ?, ended_by = ? WHERE id = ? AND ends_at > ?`,
		end.UnixMilli(), endedBy, id, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MaintenanceToAnnounce returns the windows that ended by now and whose end
// was not announced yet.
func (s *Store) MaintenanceToAnnounce(now time.Time) ([]Maintenance, error) {
	return s.scanMaintenance(s.db.Query(`SELECT `+maintenanceCols+` FROM maintenance
		WHERE announced = 0 AND ends_at <= ? ORDER BY ends_at`, now.UnixMilli()))
}

// MarkMaintenanceAnnounced records that a window's end was announced.
func (s *Store) MarkMaintenanceAnnounced(id int64) error {
	_, err := s.db.Exec(`UPDATE maintenance SET announced = 1 WHERE id = ?`, id)
	return err
}

func (s *Store) scanMaintenance(rows *sql.Rows, queryErr error) ([]Maintenance, error) {
	if queryErr != nil {
		return nil, queryErr
	}
	defer rows.Close()
	var out []Maintenance
	for rows.Next() {
		var m Maintenance
		var start, end int64
		if err := rows.Scan(&m.ID, &m.Monitor, &start, &end, &m.CreatedBy, &m.Reason, &m.EndedBy); err != nil {
			return nil, err
		}
		m.Start, m.End = time.UnixMilli(start), time.UnixMilli(end)
		out = append(out, m)
	}
	return out, rows.Err()
}

// excludeMaintenance subtracts from (ok, total) the checks of (site, monitor)
// that fell inside a maintenance window between since and now. Each window is
// an index range on the covering results index, so the count stays index-only.
func (s *Store) excludeMaintenance(site, monitor string, since time.Time, ok, total int64) (int64, int64, error) {
	ws, err := s.MaintenanceOverlapping(monitor, since, time.Now().Add(time.Hour))
	if err != nil {
		return ok, total, err
	}
	for _, w := range ws {
		from := w.Start
		if from.Before(since) {
			from = since
		}
		var wOK, wTotal int64
		if err := s.db.QueryRow(`SELECT COALESCE(SUM(ok),0), COUNT(*) FROM results
			WHERE site = ? AND monitor = ? AND checked_at >= ? AND checked_at < ?`,
			site, monitor, from.UnixMilli(), w.End.UnixMilli()).Scan(&wOK, &wTotal); err != nil {
			return ok, total, err
		}
		ok, total = ok-wOK, total-wTotal
	}
	return ok, total, nil
}
