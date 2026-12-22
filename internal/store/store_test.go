package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestResults(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	for i := 0; i < 5; i++ {
		ok := i != 2
		msg := ""
		if !ok {
			msg = "boom"
		}
		if err := s.InsertResult("local", "web", now.Add(time.Duration(i)*time.Second), ok, 42*time.Millisecond, msg); err != nil {
			t.Fatal(err)
		}
	}
	s.InsertResult("local", "other", now, true, time.Millisecond, "")

	rows, err := s.RecentResults("local", "web", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows", len(rows))
	}
	if !rows[0].Time.After(rows[1].Time) {
		t.Error("expected newest first")
	}
	if rows[0].Latency != 42*time.Millisecond {
		t.Errorf("latency = %v", rows[0].Latency)
	}

	last, ok, err := s.LatestResult("local", "web")
	if err != nil || !ok {
		t.Fatalf("LatestResult: ok=%v err=%v", ok, err)
	}
	if !last.OK {
		t.Errorf("latest web should be ok, got %+v", last)
	}
	if _, ok, _ := s.LatestResult("local", "ghost"); ok {
		t.Error("ghost should have no latest result")
	}

	up, count, err := s.UptimeSince("local", "web", now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if count != 5 || up != 0.8 {
		t.Errorf("uptime = %v over %d checks, want 0.8 over 5", up, count)
	}

	// No results yet for an unknown monitor: zero count, no error.
	_, count, err = s.UptimeSince("local", "ghost", now.Add(-time.Hour))
	if err != nil || count != 0 {
		t.Errorf("ghost: count=%d err=%v", count, err)
	}
}

func TestSitesAreIsolated(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.InsertResult("inside", "api", now, true, time.Millisecond, "")
	s.InsertResult("edge", "api", now, false, time.Millisecond, "unreachable")

	in, _, _ := s.LatestResult("inside", "api")
	ex, _, _ := s.LatestResult("edge", "api")
	if !in.OK || ex.OK {
		t.Errorf("site isolation broken: inside=%v edge=%v", in.OK, ex.OK)
	}

	sites, err := s.Sites()
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 2 || sites[0] != "edge" || sites[1] != "inside" {
		t.Errorf("Sites() = %v, want [edge inside]", sites)
	}
}

func TestIncidents(t *testing.T) {
	s := openTemp(t)
	start := time.Now().Add(-10 * time.Minute)

	if open, _ := s.HasOpenIncident("local", "web"); open {
		t.Fatal("no incident expected yet")
	}
	if err := s.OpenIncident("local", "web", "connection refused", start); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.HasOpenIncident("local", "web"); !open {
		t.Fatal("expected open incident")
	}
	// An incident on another site for the same monitor is independent.
	if open, _ := s.HasOpenIncident("edge", "web"); open {
		t.Fatal("incident must not leak across sites")
	}

	incs, err := s.Incidents(10)
	if err != nil || len(incs) != 1 {
		t.Fatalf("incidents: %v, %v", incs, err)
	}
	if !incs[0].Open() || incs[0].Reason != "connection refused" || incs[0].Site != "local" {
		t.Errorf("incident = %+v", incs[0])
	}

	if err := s.ResolveIncident("local", "web", start.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.HasOpenIncident("local", "web"); open {
		t.Fatal("expected incident resolved")
	}
	incs, _ = s.MonitorIncidents("local", "web", 10)
	if len(incs) != 1 || incs[0].Open() {
		t.Fatalf("incidents after resolve: %+v", incs)
	}
	if d := incs[0].Duration(); d != 5*time.Minute {
		t.Errorf("duration = %v", d)
	}
}

func TestPrune(t *testing.T) {
	s := openTemp(t)
	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now()

	s.InsertResult("local", "web", old, true, time.Millisecond, "")
	s.InsertResult("local", "web", recent, true, time.Millisecond, "")
	s.OpenIncident("local", "web", "old", old)
	s.ResolveIncident("local", "web", old.Add(time.Minute))
	s.OpenIncident("local", "web", "still open", old) // open incidents survive pruning

	cutoff := time.Now().Add(-24 * time.Hour)
	if err := s.Prune(cutoff, cutoff, cutoff); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.RecentResults("local", "web", 10)
	if len(rows) != 1 {
		t.Errorf("results after prune = %d, want 1", len(rows))
	}
	incs, _ := s.Incidents(10)
	if len(incs) != 1 || !incs[0].Open() {
		t.Errorf("incidents after prune = %+v, want the open one", incs)
	}
}

// TestPruneSplitRetention keeps stats short but the incident (alert) history
// long: an old resolved incident survives a results-only prune.
func TestPruneSplitRetention(t *testing.T) {
	s := openTemp(t)
	old := time.Now().Add(-48 * time.Hour)

	s.InsertResult("local", "web", old, true, time.Millisecond, "")
	s.OpenIncident("local", "web", "old outage", old)
	s.ResolveIncident("local", "web", old.Add(time.Minute))

	// Prune results older than 24h, but keep incidents for a year.
	day := time.Now().Add(-24 * time.Hour)
	if err := s.Prune(day, day, time.Now().Add(-365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.RecentResults("local", "web", 10); len(rows) != 0 {
		t.Errorf("results after prune = %d, want 0", len(rows))
	}
	if incs, _ := s.Incidents(10); len(incs) != 1 {
		t.Errorf("incidents after prune = %d, want 1 (kept for legal retention)", len(incs))
	}
}

// TestPruneSuccessSplit: the success window trims raw ok=1 rows early while
// raw failures — the SLA evidence — live the full results window, and the
// rollup counters (the SLA arithmetic) survive both.
func TestPruneSuccessSplit(t *testing.T) {
	s := openTemp(t)
	old := time.Now().Add(-48 * time.Hour)

	s.InsertResult("local", "web", old, true, time.Millisecond, "")
	s.InsertResult("local", "web", old.Add(time.Minute), false, time.Millisecond, "boom")
	s.InsertResult("local", "web", time.Now(), true, time.Millisecond, "")
	if err := s.RollupHourlySince(old.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Successes: 24h. Failures/results: 7 days. Incidents: a year.
	now := time.Now()
	if err := s.Prune(now.Add(-24*time.Hour), now.Add(-7*24*time.Hour), now.Add(-365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.RecentResults("local", "web", 10)
	if len(rows) != 2 {
		t.Fatalf("rows after prune = %d, want 2 (recent success + old failure)", len(rows))
	}
	for _, r := range rows {
		if r.OK && r.Time.Before(now.Add(-24*time.Hour)) {
			t.Errorf("old success survived the success window: %+v", r)
		}
	}
	if fails, _ := s.FailedResults("local", "web", now.Add(-7*24*time.Hour), 10); len(fails) != 1 {
		t.Errorf("old failure must survive until the results window: %d", len(fails))
	}
	// The counters still know about all three checks: uptime math is untouched.
	if up, count, _ := s.UptimeFromRollup("local", "web", now.Add(-72*time.Hour)); count != 3 || up < 0.66 || up > 0.67 {
		t.Errorf("rollup after prune: up=%.3f count=%d, want 2/3 over 3", up, count)
	}
}

// TestResultWarningRoundTrip: the warning flag survives storage,
// and a warning result counts as fully UP in every availability figure — raw
// and rollup.
func TestResultWarningRoundTrip(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	if err := s.InsertResultFull("local", "web", now, true, true, 5*time.Millisecond,
		"TLS certificate expires in 13d (2026-09-22)"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.RecentResults("local", "web", 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if !rows[0].OK || !rows[0].Warning {
		t.Errorf("want ok+warning, got %+v", rows[0])
	}
	if up, count, _ := s.UptimeSince("local", "web", now.Add(-time.Hour)); count != 1 || up != 1.0 {
		t.Errorf("raw uptime = %.3f over %d, want 1.0 — a warning must not degrade availability", up, count)
	}
	if err := s.RollupHourlySince(now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if up, count, _ := s.UptimeFromRollup("local", "web", now.Add(-2*time.Hour)); count != 1 || up != 1.0 {
		t.Errorf("rollup uptime = %.3f over %d, want 1.0", up, count)
	}
}

// TestBackup: VACUUM INTO produces an openable, complete copy and refuses to
// clobber an existing file.
func TestBackup(t *testing.T) {
	s := openTemp(t)
	s.InsertResult("local", "web", time.Now(), true, time.Millisecond, "")

	dst := filepath.Join(t.TempDir(), "backup.db")
	if err := s.Backup(dst); err != nil {
		t.Fatal(err)
	}
	copy, err := Open(dst)
	if err != nil {
		t.Fatalf("backup does not open: %v", err)
	}
	defer copy.Close()
	if rows, _ := copy.RecentResults("local", "web", 10); len(rows) != 1 {
		t.Errorf("backup rows = %d, want 1", len(rows))
	}
	if err := s.Backup(dst); err == nil {
		t.Error("backing up onto an existing file must fail, not clobber it")
	}
}

// TestMigrationFromLegacySchema opens a pre-multi-site database (no site column)
// and verifies the idempotent ALTER adds it, defaulting old rows to 'local'.
func TestMigrationFromLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE results (id INTEGER PRIMARY KEY, monitor TEXT NOT NULL,
			checked_at INTEGER NOT NULL, ok INTEGER NOT NULL, latency_ms INTEGER NOT NULL,
			message TEXT NOT NULL DEFAULT '');
		CREATE TABLE incidents (id INTEGER PRIMARY KEY, monitor TEXT NOT NULL,
			started_at INTEGER NOT NULL, resolved_at INTEGER, reason TEXT NOT NULL DEFAULT '');
		INSERT INTO results (monitor, checked_at, ok, latency_ms) VALUES ('web', 1000, 1, 5);
		INSERT INTO incidents (monitor, started_at, reason) VALUES ('web', 1000, 'legacy');
	`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path) // runs the migration
	if err != nil {
		t.Fatalf("Open on legacy db: %v", err)
	}
	defer s.Close()

	rows, err := s.RecentResults("local", "web", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("legacy result not readable under site 'local': %d rows", len(rows))
	}
	if open, _ := s.HasOpenIncident("local", "web"); !open {
		t.Error("legacy open incident not readable under site 'local'")
	}
	// Opening again must be a no-op (idempotent migration).
	s.Close()
	if s2, err := Open(path); err != nil {
		t.Fatalf("re-open after migration: %v", err)
	} else {
		s2.Close()
	}
}

func TestLatencySeries(t *testing.T) {
	s := openTemp(t)
	base := time.Now().Add(-2 * time.Hour).Truncate(10 * time.Minute) // align to bucket edge
	// Two 10-min buckets with distinct averages; a failure is excluded.
	s.InsertResult("hub", "web", base, true, 10*time.Millisecond, "")
	s.InsertResult("hub", "web", base.Add(2*time.Minute), true, 20*time.Millisecond, "") // avg 15
	s.InsertResult("hub", "web", base.Add(11*time.Minute), true, 40*time.Millisecond, "")
	s.InsertResult("hub", "web", base.Add(12*time.Minute), false, 999*time.Millisecond, "boom") // ignored (not ok)

	pts, err := s.LatencySeries("hub", "web", base.Add(-time.Minute), int64((10 * time.Minute).Milliseconds()))
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 {
		t.Fatalf("buckets = %d, want 2 (%+v)", len(pts), pts)
	}
	if pts[0].MS != 15 {
		t.Errorf("bucket 0 avg = %v, want 15", pts[0].MS)
	}
	if pts[1].MS != 40 {
		t.Errorf("bucket 1 avg = %v, want 40 (failure excluded)", pts[1].MS)
	}
}

// TestSetDefaultPageAtomic: a bad slug must not clear the existing default.
func TestSetDefaultPageAtomic(t *testing.T) {
	s := openTemp(t)
	s.CreateStatusPage("main", "Main")
	s.CreateStatusPage("other", "Other")
	if err := s.SetDefaultPage("main"); err != nil {
		t.Fatal(err)
	}
	// Point at a non-existent slug: should error and leave "main" as default.
	if err := s.SetDefaultPage("ghost"); err == nil {
		t.Error("expected an error for an unknown slug")
	}
	def, ok, err := s.DefaultPage()
	if err != nil || !ok || def.Slug != "main" {
		t.Errorf("default page = %q (ok=%v) after bad slug, want main preserved", def.Slug, ok)
	}
}

// TestDeleteMonitorFully removes definition + data + deployments atomically.
func TestDeleteMonitorFully(t *testing.T) {
	s := openTemp(t)
	s.UpsertMonitor("web", "http", "", "name: web\ntype: http\nurl: http://x\n")
	s.InsertResult("hub", "web", time.Now(), true, time.Millisecond, "")
	s.OpenIncident("hub", "web", "boom", time.Now())
	s.SetProbeDeployments("web", []string{"edge1"})

	if err := s.DeleteMonitorFully("hub", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMonitor("web"); err == nil {
		t.Error("monitor row not deleted")
	}
	if rows, _ := s.RecentResults("hub", "web", 5); len(rows) != 0 {
		t.Error("results not deleted")
	}
	if open, _ := s.HasOpenIncident("hub", "web"); open {
		t.Error("incident not deleted")
	}
	if sites, _ := s.ProbeDeploymentSites("web"); len(sites) != 0 {
		t.Error("deployments not deleted")
	}
	// Deleting a ghost reports not-found.
	if err := s.DeleteMonitorFully("hub", "ghost"); err != ErrNotFound {
		t.Errorf("delete ghost = %v, want ErrNotFound", err)
	}
}

// The planner needs statistics, or every "latest per probe" query reads the
// whole results index: a database is analysed when opened, and the duplicate
// stats_hourly index is gone.
func TestOpenAnalysesTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 0; i < 50; i++ {
		s.InsertResult("local", "web", now.Add(time.Duration(i)*time.Second), true, time.Millisecond, "")
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_stat1 WHERE idx = 'idx_results_cover'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("results index not analysed: n=%d err=%v", n, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'idx_stats_hourly'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("idx_stats_hourly still there: n=%d err=%v", n, err)
	}
}
