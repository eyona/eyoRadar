package store

import (
	"testing"
	"time"
)

func TestRollupHourly(t *testing.T) {
	s := openTemp(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	// Hour 0: two ok (10, 20 ms) + one failure (excluded from latency).
	s.InsertResult("hub", "web", base.Add(5*time.Minute), true, 10*time.Millisecond, "")
	s.InsertResult("hub", "web", base.Add(10*time.Minute), true, 20*time.Millisecond, "")
	s.InsertResult("hub", "web", base.Add(15*time.Minute), false, 5000*time.Millisecond, "timeout")
	// Hour 1: one ok (40 ms).
	s.InsertResult("hub", "web", base.Add(65*time.Minute), true, 40*time.Millisecond, "")

	if err := s.RollupHourlySince(base.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Latency series: bucket0 avg = 15 (ok only), bucket1 = 40.
	pts, err := s.LatencySeriesRollup("hub", "web", base.Add(-time.Minute), hourMs)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 {
		t.Fatalf("points = %d, want 2 (%+v)", len(pts), pts)
	}
	if pts[0].MS != 15 || pts[1].MS != 40 {
		t.Errorf("avgs = %v / %v, want 15 / 40 (failure excluded)", pts[0].MS, pts[1].MS)
	}

	// Uptime: 3 ok of 4 total = 0.75.
	up, count, err := s.UptimeFromRollup("hub", "web", base.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if count != 4 || up != 0.75 {
		t.Errorf("uptime = %v over %d, want 0.75 over 4", up, count)
	}

	// Idempotent: re-running yields the same rollup, not doubled counts.
	if err := s.RollupHourlySince(base.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, count, _ := s.UptimeFromRollup("hub", "web", base.Add(-time.Minute)); count != 4 {
		t.Errorf("after re-run, total = %d, want 4 (idempotent)", count)
	}

	// A late arrival in hour 0 is picked up on the next rollup of that window.
	s.InsertResult("hub", "web", base.Add(20*time.Minute), true, 30*time.Millisecond, "")
	if err := s.RollupHourlySince(base); err != nil {
		t.Fatal(err)
	}
	pts, _ = s.LatencySeriesRollup("hub", "web", base.Add(-time.Minute), hourMs)
	if pts[0].MS != 20 { // (10+20+30)/3
		t.Errorf("bucket0 avg after late arrival = %v, want 20", pts[0].MS)
	}
}

// TestPrunePreservesRollups checks the year-floor: raw pruned short, rollups kept.
func TestPrunePreservesRollups(t *testing.T) {
	s := openTemp(t)
	old := time.Now().Add(-40 * 24 * time.Hour) // 40 days ago
	s.InsertResult("hub", "web", old, true, 10*time.Millisecond, "")
	if err := s.RollupHourlySince(old.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Prune raw older than 30 days; rollups keep a year.
	cut := time.Now().Add(-30 * 24 * time.Hour)
	if err := s.Prune(cut, cut, cut); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.RecentResults("hub", "web", 10); len(rows) != 0 {
		t.Errorf("raw not pruned: %d rows", len(rows))
	}
	if _, count, _ := s.UptimeFromRollup("hub", "web", time.Now().Add(-365*24*time.Hour)); count != 1 {
		t.Error("rollup should survive a 30-day raw prune (kept for a year)")
	}
}
