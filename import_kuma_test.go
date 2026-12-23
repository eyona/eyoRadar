package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/store"
)

func TestImportKuma(t *testing.T) {
	dir := t.TempDir()
	cfg, dbPath, kumaPath := filepath.Join(dir, "c.yaml"), filepath.Join(dir, "e.db"), filepath.Join(dir, "kuma.db")
	if err := os.WriteFile(cfg, []byte("database: "+dbPath+"\nsite: paris\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := sql.Open("sqlite", kumaPath)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().AddDate(0, 0, -100).Truncate(time.Hour)
	ts := func(d time.Duration) string { return at.Add(d).Format("2006-01-02 15:04:05.000") }
	if _, err := k.Exec(`CREATE TABLE monitor (id INTEGER PRIMARY KEY, name TEXT, type TEXT, active BOOLEAN, interval INTEGER, url TEXT, hostname TEXT, port INTEGER, created_date DATETIME);
		CREATE TABLE heartbeat (id INTEGER PRIMARY KEY, important BOOLEAN, monitor_id INTEGER, status SMALLINT, msg TEXT, time DATETIME, ping INTEGER, duration INTEGER);
		INSERT INTO monitor VALUES (1, 'API /health', 'http', 1, 60, 'https://example.com/health', NULL, NULL, '2020-01-01 00:00:00'),
			(2, 'taken', 'port', 1, 60, NULL, 'h', 22, '2020-01-01 00:00:00'), (3, 'job', 'push', 1, 60, NULL, NULL, NULL, '2020-01-01 00:00:00');
		INSERT INTO heartbeat (important, monitor_id, status, msg, time, ping, duration) VALUES
			(1, 1, 1, '', '` + ts(0) + `', 10, 0), (1, 1, 0, 'boom', '` + ts(time.Minute) + `', NULL, 60),
			(1, 1, 1, '', '` + ts(2*time.Minute) + `', 10, 60), (0, 1, 1, '', '` + ts(3*time.Minute) + `', 10, 60)`); err != nil {
		t.Fatal(err)
	}
	k.Close()
	run := func(apply bool) string {
		t.Helper()
		var out bytes.Buffer
		if err := importKuma(cfg, kumaPath, apply, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	if err := importKuma(cfg, kumaPath, true, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "start eyoRadar once") {
		t.Fatalf("import before the first start: %v", err)
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("the refused import created a database")
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.SaveSettings(store.Settings{SiteTitle: "x"})
	st.UpsertMonitor("taken", "ping", "", "name: taken\ntype: ping\nhost: other\n")
	st.Close()

	out := run(false)
	for _, want := range []string{"1 new, 0 already there, 2 not imported", "Nothing was written", "another probe already has this name", `no equivalent for type "push"`} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	run(true)
	if out := run(true); !strings.Contains(out, "0 new, 1 already there") || !strings.Contains(out, "nothing to add") {
		t.Errorf("second import:\n%s", out)
	}
	st, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if up, n, _ := st.UptimeFromRollup("paris", "API /health", at.Add(-time.Hour)); n != 4 || up != 0.75 {
		t.Errorf("uptime %v over %d checks", up, n)
	}
	if m, _ := st.GetMonitor("taken"); m.Type != "ping" {
		t.Error("an existing probe was overwritten")
	}
}
