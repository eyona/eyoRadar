package store

import (
	"testing"
	"time"
)

func TestCountDownNow(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	// web: latest is down (flapping — up then down). db: latest up. old: stale down.
	s.InsertResult("local", "web", now.Add(-time.Second), true, time.Millisecond, "")
	s.InsertResult("local", "web", now, false, time.Millisecond, "boom")
	s.InsertResult("local", "db", now, true, time.Millisecond, "")
	s.InsertResult("local", "old", now.Add(-time.Hour), false, time.Millisecond, "boom")

	n, err := s.CountDownNow(15 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 { // only web; db is up, old is outside the window
		t.Errorf("CountDownNow = %d, want 1", n)
	}
}

func TestSiteSummariesAndMonitors(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.InsertResult("core01", "web", now.Add(-time.Minute), true, 5*time.Millisecond, "")
	s.InsertResult("core01", "db", now, true, time.Millisecond, "")
	s.InsertResult("edge1", "web", now.Add(-2*time.Hour), false, 9*time.Millisecond, "")

	sums, err := s.SiteSummaries([]string{"core01", "edge1"})
	if err != nil {
		t.Fatal(err)
	}
	if sums["core01"].Monitors != 2 {
		t.Errorf("core01 monitors = %d, want 2", sums["core01"].Monitors)
	}
	if !sums["core01"].LastSeen.Equal(now.Truncate(time.Millisecond)) && sums["core01"].LastSeen.Before(now.Add(-time.Second)) {
		t.Errorf("core01 last-seen not the newest result: %v", sums["core01"].LastSeen)
	}
	if sums["edge1"].Monitors != 1 {
		t.Errorf("edge1 monitors = %d, want 1", sums["edge1"].Monitors)
	}

	mons, err := s.SiteMonitors("core01")
	if err != nil {
		t.Fatal(err)
	}
	if len(mons) != 2 || mons[0] != "db" || mons[1] != "web" {
		t.Errorf("core01 monitors = %v, want [db web]", mons)
	}
	if m, _ := s.SiteMonitors("edge1"); len(m) != 1 || m[0] != "web" {
		t.Errorf("edge1 monitors = %v", m)
	}
}

// TestSiteSummaryOfSilentNode: a node with nothing in the recent window still
// reports its exact last sighting (and its probe count from the rollup), so the
// Nodes strip can show it as stale rather than as "never seen".
func TestSiteSummaryOfSilentNode(t *testing.T) {
	s := openTemp(t)
	long := time.Now().Add(-30 * time.Hour) // well outside the recent window
	s.InsertResult("dead", "web", long, true, time.Millisecond, "")
	s.InsertResult("dead", "db", long, true, time.Millisecond, "")
	if err := s.RollupHourlySince(long.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	sums, err := s.SiteSummaries([]string{"dead", "never"})
	if err != nil {
		t.Fatal(err)
	}
	d := sums["dead"]
	if d.LastSeen.IsZero() || d.LastSeen.Unix() != long.Unix() {
		t.Errorf("silent node last-seen = %v, want the real %v", d.LastSeen, long)
	}
	if d.Monitors != 2 {
		t.Errorf("silent node probes = %d, want 2 (from the rollup)", d.Monitors)
	}
	if n := sums["never"]; !n.LastSeen.IsZero() || n.Monitors != 0 {
		t.Errorf("unknown node = %+v, want empty", n)
	}
}
