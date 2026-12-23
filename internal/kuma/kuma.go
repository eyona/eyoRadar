// Package kuma reads an Uptime Kuma SQLite database (1.x and 2.x) and turns its
// monitors and their history into eyoRadar probes, hourly counters and
// incidents. It only ever reads: the database is opened read-only.
package kuma

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/check"
	"eyoradar/internal/config"

	_ "modernc.org/sqlite"
)

// Source is an open Uptime Kuma database.
type Source struct {
	db *sql.DB
	// stats is true on 2.x, which keeps hourly (30 days) and daily (a year)
	// counters and drops most raw heartbeats after a day. 1.x keeps every
	// heartbeat, and no counters.
	stats  bool
	hourly bool
}

// Probe is one Kuma monitor, translated.
type Probe struct {
	ID      int64 // Kuma's monitor id
	Kind    string
	Monitor config.Monitor
	Enabled bool // false: paused in Kuma, or Blocked
	// Blocked lists the settings that have no equivalent and would change the
	// verdict. Such a probe is imported paused rather than raise false alarms.
	Blocked []string
	Notes   []string // harmless differences, worth a line
	// Unsupported, when set, is why the monitor cannot be imported at all.
	Unsupported string

	created time.Time
}

// Open opens the database read-only.
func Open(path string) (*Source, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	q := "mode=ro&_pragma=busy_timeout(5000)"
	// A lone copy of a WAL database cannot be opened read-only in the ordinary
	// way (SQLite wants its -shm file); nobody writes to it, so say so.
	if fi, err := os.Stat(abs + "-wal"); err != nil || fi.Size() == 0 {
		q += "&immutable=1"
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: abs}).EscapedPath()+"?"+q)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Source{db: db}
	for _, t := range []string{"monitor", "heartbeat"} {
		ok, err := s.hasTable(t)
		if err == nil && !ok {
			err = fmt.Errorf("%s: not an Uptime Kuma database (no %q table)", path, t)
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	if s.stats, err = s.hasTable("stat_daily"); err == nil && s.stats {
		// Empty counters: a 2.x that has not converted its 1.x heartbeats yet.
		err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM stat_daily)`).Scan(&s.stats)
	}
	if err == nil {
		s.hourly, err = s.hasTable("stat_hourly")
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Source) Close() error { return s.db.Close() }

// Format names the database layout, for the report.
func (s *Source) Format() string {
	if s.stats {
		return "2.x: hourly counters for the last 30 days, daily ones before"
	}
	return "1.x: every heartbeat kept"
}

func (s *Source) hasTable(name string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	return n > 0, err
}

// row is a monitor row by column name: the columns vary a lot from one Kuma
// version to the next, and a missing one simply reads as empty.
type row map[string]any

func (r row) str(col string) string {
	switch v := r[col].(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case []byte:
		return strings.TrimSpace(string(v))
	default:
		return fmt.Sprint(v)
	}
}

func (r row) num(col string) float64 {
	switch v := r[col].(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	case bool:
		if v {
			return 1
		}
		return 0
	}
	f, _ := strconv.ParseFloat(r.str(col), 64)
	return f
}

func (r row) int(col string) int   { return int(r.num(col)) }
func (r row) bool(col string) bool { return r.num(col) != 0 }

func (r row) time(col string) time.Time {
	if t, ok := r[col].(time.Time); ok {
		return t.UTC()
	}
	t, _ := parseTime(r.str(col))
	return t
}

// parseTime reads the UTC date-times Kuma stores as text.
func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} { // both accept fractions
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unreadable date %q", s)
}

func (s *Source) monitors() ([]row, error) {
	rows, err := s.db.Query(`SELECT * FROM monitor ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []row
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := row{}
		for i, c := range cols {
			r[c] = vals[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Probes returns every monitor, translated, in Kuma's creation order. Kuma's
// groups are not probes: they become the group of the monitors they hold.
func (s *Source) Probes() ([]Probe, error) {
	rows, err := s.monitors()
	if err != nil {
		return nil, err
	}
	byID := map[int64]row{}
	for _, r := range rows {
		byID[int64(r.int("id"))] = r
	}
	used := map[string]bool{}
	var out []Probe
	for _, r := range rows {
		if r.str("type") == "group" {
			continue
		}
		p := translate(r)
		p.Monitor.Group, p.Enabled = placement(r, byID)
		p.Monitor.Name = uniqueName(r.str("name"), p.ID, used)
		if p.Unsupported == "" {
			if err := validate(p.Monitor); err != nil {
				p.Unsupported = err.Error()
			}
		}
		if len(p.Blocked) > 0 {
			p.Enabled = false
		}
		out = append(out, p)
	}
	return out, nil
}

// uniqueName keeps Kuma's name, numbered when several monitors share it:
// eyoRadar knows a probe by its name.
func uniqueName(name string, id int64, used map[string]bool) string {
	if name == "" {
		name = fmt.Sprintf("monitor %d", id)
	}
	n := name
	for i := 2; used[n]; i++ {
		n = fmt.Sprintf("%s (%d)", name, i)
	}
	used[n] = true
	return n
}

// placement walks up Kuma's nested groups: their names make the probe's group,
// and one paused ancestor pauses everything under it.
func placement(r row, byID map[int64]row) (group string, active bool) {
	active = r.bool("active")
	var path []string
	for depth := 0; depth < 20; depth++ { // a cycle cannot trap us
		parent, ok := byID[int64(r.int("parent"))]
		if !ok {
			break
		}
		r = parent
		active = active && r.bool("active")
		// "/" and "," have a meaning in alert routes and account scopes.
		path = append([]string{strings.NewReplacer("/", "-", ",", " ", ";", " ").Replace(r.str("name"))}, path...)
	}
	return strings.Join(path, " - "), active
}

// validate runs the probe through the same checks as one typed in the admin UI.
func validate(m config.Monitor) error {
	c := &config.Config{}
	if err := c.SetMonitors([]config.Monitor{m}); err != nil {
		return trimPrefix(err, m.Name)
	}
	_, err := check.New(c.Monitors[0])
	return trimPrefix(err, m.Name)
}

func trimPrefix(err error, name string) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.TrimPrefix(err.Error(), fmt.Sprintf("monitor %q: ", name)))
}
