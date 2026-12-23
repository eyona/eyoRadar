package kuma

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/store"
)

const v1Schema = `
CREATE TABLE monitor (id INTEGER PRIMARY KEY, name TEXT, active BOOLEAN DEFAULT 1, interval INTEGER DEFAULT 60,
 url TEXT, type TEXT, hostname TEXT, port INTEGER, created_date DATETIME DEFAULT '2020-01-01 00:00:00', keyword TEXT,
 maxretries INTEGER DEFAULT 0, ignore_tls BOOLEAN DEFAULT 0, upside_down BOOLEAN DEFAULT 0, maxredirects INTEGER DEFAULT 10,
 accepted_statuscodes_json TEXT DEFAULT '["200-299"]', dns_resolve_type TEXT, dns_resolve_server TEXT, method TEXT DEFAULT 'GET',
 body TEXT, headers TEXT, auth_method TEXT, basic_auth_user TEXT, basic_auth_pass TEXT, proxy_id INTEGER,
 expiry_notification BOOLEAN DEFAULT 1, database_connection_string TEXT, database_query TEXT, resend_interval INTEGER DEFAULT 0,
 parent INTEGER, invert_keyword BOOLEAN DEFAULT 0, timeout DOUBLE DEFAULT 48);
CREATE TABLE heartbeat (id INTEGER PRIMARY KEY, important BOOLEAN DEFAULT 0, monitor_id INTEGER, status SMALLINT,
 msg TEXT, time DATETIME, ping INTEGER, duration INTEGER DEFAULT 0);`

const v2Schema = `
CREATE TABLE stat_hourly (id INTEGER PRIMARY KEY, monitor_id INTEGER, timestamp INTEGER, ping FLOAT, ping_min FLOAT, ping_max FLOAT, up SMALLINT, down SMALLINT, extras TEXT);
CREATE TABLE stat_daily (id INTEGER PRIMARY KEY, monitor_id INTEGER, timestamp INTEGER, ping FLOAT, ping_min FLOAT, ping_max FLOAT, up SMALLINT, down SMALLINT, extras TEXT);`

// newKuma writes a database in WAL mode, as Kuma's are, and closes it.
func newKuma(t *testing.T, stmts ...string) *Source {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kuma #1?.db") // characters a URI would trip on
	tmp := filepath.Join(t.TempDir(), "k.db")
	db, err := sql.Open("sqlite", tmp+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append([]string{v1Schema}, stmts...) {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	db.Close()
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTranslate(t *testing.T) {
	s := newKuma(t, `
INSERT INTO monitor (id, name, type, active) VALUES (1, 'Clients', 'group', 1), (2, 'Acme/EU', 'group', 0);
UPDATE monitor SET parent = 1 WHERE id = 2;
INSERT INTO monitor (id, name, type, url, maxretries, resend_interval, parent, headers, auth_method, basic_auth_user, basic_auth_pass)
 VALUES (3, 'site', 'http', 'https://example.com', 2, 10, 1, '{"X-A":"b"}', 'basic', 'u', 'p');
INSERT INTO monitor (id, name, type, url, keyword, parent) VALUES (4, 'site', 'keyword', 'http://example.com', 'a.b', 2);
INSERT INTO monitor (id, name, type, hostname, port) VALUES (5, 'ssh', 'port', 'h', 22);
INSERT INTO monitor (id, name, type, hostname, port, dns_resolve_type, dns_resolve_server) VALUES (6, 'ptr', 'dns', '192.0.2.1', 53, 'PTR', '1.1.1.1, 9.9.9.9');
INSERT INTO monitor (id, name, type, database_connection_string) VALUES
 (7, 'pg', 'postgres', 'postgres://u:p@h/db?ssl=true'), (8, 'red', 'redis', 'redis://:s3@h:6380'), (9, 'reds', 'redis', 'rediss://h');
INSERT INTO monitor (id, name, type, url, upside_down, accepted_statuscodes_json) VALUES (10, 'flip', 'http', 'http://h', 1, '["200-299","401"]');
INSERT INTO monitor (id, name, type) VALUES (11, 'job', 'push');
INSERT INTO monitor (id, name, type, url, accepted_statuscodes_json) VALUES (12, 'teapot', 'http', 'http://h', '["418"]');
INSERT INTO monitor (id, name, type, hostname, port) VALUES (13, 'noport', 'port', 'h', NULL);`)
	ps, err := s.Probes()
	if err != nil {
		t.Fatal(err)
	}
	by := map[int64]Probe{}
	for _, p := range ps {
		by[p.ID] = p
	}
	if len(ps) != 11 {
		t.Fatalf("%d probes, want 11 (groups are not probes)", len(ps))
	}
	p := by[3]
	m := p.Monitor
	if !p.Enabled || m.Name != "site" || m.Group != "Clients" || m.FailureThreshold != 3 ||
		m.Realert.D() != 10*time.Minute || m.Timeout.D() != 48*time.Second || m.CertExpiryWarn != certWarn ||
		m.Headers["X-A"] != "b" || m.Headers["Authorization"] != "Basic dTpw" || m.ExpectStatus != 0 {
		t.Errorf("http: %+v", p)
	}
	p = by[4]
	if p.Enabled || p.Monitor.Name != "site (2)" || p.Monitor.Group != "Clients - Acme-EU" || p.Monitor.BodyRegex != `a\.b` {
		t.Errorf("keyword under a paused group: %+v", p)
	}
	if m := by[5].Monitor; m.Type != "tcp" || m.Host != "h" || m.Port != 22 {
		t.Errorf("port: %+v", m)
	}
	if m := by[6].Monitor; m.Query != "1.2.0.192.in-addr.arpa." || m.Host != "1.1.1.1" || len(by[6].Notes) != 1 {
		t.Errorf("dns: %+v", by[6])
	}
	if m := by[7].Monitor; m.DSN != "postgres://u:p@h/db?sslmode=require" || m.Query != "SELECT 1" {
		t.Errorf("postgres: %+v", m)
	}
	if m := by[8].Monitor; m.Host != "h" || m.Port != 6380 || m.Password != "s3" {
		t.Errorf("redis: %+v", m)
	}
	if p := by[10]; p.Enabled || len(p.Blocked) != 2 {
		t.Errorf("a setting we cannot honor must pause the probe: %+v", p)
	}
	if by[12].Monitor.ExpectStatus != 418 {
		t.Errorf("single status code: %+v", by[12])
	}
	for _, id := range []int64{9, 11, 13} {
		if by[id].Unsupported == "" {
			t.Errorf("monitor %d should not be importable: %+v", id, by[id])
		}
	}
}

func TestKeywordRegex(t *testing.T) {
	re := regexp.MustCompile(keywordRegex(`{"status":"ok"`))
	for _, body := range []string{`{"status":"ok"}`, "{\n  \"status\": \"ok\"\n}"} {
		if !re.MatchString(body) {
			t.Errorf("%q does not match", body)
		}
	}
	if re.MatchString(`{"status":"ko"}`) {
		t.Error("matches another value")
	}
}

func TestHistoryV1(t *testing.T) {
	s := newKuma(t, `
INSERT INTO monitor (id, name, type, hostname) VALUES (1, 'gw', 'ping', 'h');
INSERT INTO heartbeat (monitor_id, important, status, msg, time, ping, duration) VALUES
 (1, 1, 1, '', '2026-03-01 10:00:00.123', 10, 0),
 (1, 0, 1, '', '2026-03-01 10:01:00', 30, 60),
 (1, 0, 2, 'slow', '2026-03-01 10:02:00', NULL, 60),
 (1, 1, 0, 'timeout', '2026-03-01 11:00:00', NULL, 60),
 (1, 0, 0, 'timeout', '2026-03-01 11:01:00', NULL, 60),
 (1, 1, 1, '', '2026-03-01 11:05:00', 20, 60),
 (1, 1, 3, '', '2026-03-01 12:00:00', NULL, 60),
 (1, 1, 0, 'gone', '2026-03-01 13:00:00', NULL, 60),
 (1, 1, 1, '', '2026-03-09 13:00:00', 20, 690600);`)
	ps, _ := s.Probes()
	hours, inc, err := s.History(ps[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(hours) != 4 { // the maintenance-only hour holds nothing
		t.Fatalf("hours: %+v", hours)
	}
	if h := hours[0]; h.Total != 3 || h.OK != 2 || h.SumMS != 40 || h.MinMS != 10 || h.MaxMS != 30 ||
		!h.Hour.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("first hour: %+v", h)
	}
	if len(inc) != 2 || inc[0].Duration() != 5*time.Minute || inc[0].Reason != "timeout" {
		t.Fatalf("incidents: %+v", inc)
	}
	// Paused while down for a week: the outage stops where it was last seen.
	if d := inc[1].Duration(); d != 10*time.Minute {
		t.Errorf("silence counted as outage: %s", d)
	}
}

// On 2.x a day is one total: it must come out to the unit, its failures on the
// hours of the outage, and never twice where hourly counters exist.
func TestHistoryV2(t *testing.T) {
	d := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	ts := func(t time.Time) string { return t.Format("2006-01-02 15:04:05") }
	s := newKuma(t, v2Schema,
		`INSERT INTO monitor (id, name, type, hostname) VALUES (1, 'gw', 'ping', 'h')`,
		`INSERT INTO heartbeat (monitor_id, important, status, msg, time, duration) VALUES
		 (1, 1, 0, 'down', '`+ts(d.Add(3*time.Hour))+`', 60), (1, 1, 1, '', '`+ts(d.Add(5*time.Hour))+`', 60)`,
		`INSERT INTO stat_daily (monitor_id, timestamp, ping, up, down) VALUES
		 (1, `+itoa(d.Unix())+`, 20, 1317, 123), (1, `+itoa(d.Add(day).Unix())+`, 20, 1440, 0), (1, `+itoa(d.Add(2*day).Unix())+`, 0, 0, 0)`,
		`INSERT INTO stat_hourly (monitor_id, timestamp, ping, ping_min, ping_max, up, down) VALUES
		 (1, `+itoa(d.Add(day+23*time.Hour).Unix())+`, 7, 5, 9, 60, 0)`)
	ps, _ := s.Probes()
	hours, inc, err := s.History(ps[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(hours) != 48 || len(inc) != 1 {
		t.Fatalf("%d hours, %d incidents", len(hours), len(inc))
	}
	sum := func(hs []store.HourStat) (total, ok int64) {
		for _, h := range hs {
			total, ok = total+h.Total, ok+h.OK
		}
		return
	}
	if n, ok := sum(hours[:24]); n != 1440 || ok != 1317 {
		t.Errorf("first day: %d checks, %d ok", n, ok)
	}
	if n, ok := sum(hours[24:]); n != 1440 || ok != 1440 {
		t.Errorf("second day: %d checks, %d ok", n, ok)
	}
	if hours[3].OK != 0 || hours[4].OK != 0 || hours[12].OK != 60 {
		t.Errorf("failures not on the outage: %+v", hours[:13])
	}
	if h := hours[47]; h.Total != 60 || h.MinMS != 5 {
		t.Errorf("hourly counter altered: %+v", h)
	}
}

// 2.x heartbeats do not show a pause: the counters do.
func TestPausedWhileDownV2(t *testing.T) {
	d := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s := newKuma(t, v2Schema,
		`INSERT INTO monitor (id, name, type, hostname) VALUES (1, 'gw', 'ping', 'h')`,
		`INSERT INTO heartbeat (monitor_id, important, status, time) VALUES
		 (1, 1, 0, '2026-03-01 20:00:00'), (1, 1, 1, '2026-04-01 09:00:00')`,
		`INSERT INTO stat_daily (monitor_id, timestamp, ping, up, down) VALUES
		 (1, `+itoa(d.Unix())+`, 20, 1200, 240), (1, `+itoa(d.AddDate(0, 0, 31).Unix())+`, 20, 900, 0)`)
	ps, _ := s.Probes()
	_, inc, err := s.History(ps[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(inc) != 1 || inc[0].Duration() != 4*time.Hour {
		t.Fatalf("incidents: %+v", inc)
	}
}

// Seen on a real database: Kuma stopped while probes were down, back months
// later, its counters starting then. Nobody measured an outage in between.
func TestStoppedWhileDownV2(t *testing.T) {
	back := time.Date(2026, 5, 15, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		before string // counters of the day the outage began
		want   []time.Duration
	}{
		"no counters at the start": {"", nil},
		"counters at the start": {`, (1, ` + itoa(time.Date(2025, 12, 30, 0, 0, 0, 0, time.UTC).Unix()) + `, 20, 1200, 240)`,
			[]time.Duration{4 * time.Hour}},
	} {
		s := newKuma(t, v2Schema,
			`INSERT INTO monitor (id, name, type, hostname) VALUES (1, 'gw', 'ping', 'h')`,
			`INSERT INTO heartbeat (monitor_id, important, status, time) VALUES
			 (1, 1, 0, '2025-12-30 20:00:00'), (1, 1, 1, '2026-05-15 16:56:55')`,
			`INSERT INTO stat_daily (monitor_id, timestamp, ping, up, down) VALUES
			 (1, `+itoa(back.Unix())+`, 20, 400, 3)`+c.before)
		ps, _ := s.Probes()
		_, inc, err := s.History(ps[0])
		if err != nil {
			t.Fatal(err)
		}
		if len(inc) != len(c.want) || (len(inc) == 1 && inc[0].Duration() != c.want[0]) {
			t.Errorf("%s: %+v", name, inc)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestOpenRejectsOtherDatabases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	db, _ := sql.Open("sqlite", path)
	db.Exec(`CREATE TABLE a (b)`)
	db.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "not an Uptime Kuma") {
		t.Fatalf("err = %v", err)
	}
}
