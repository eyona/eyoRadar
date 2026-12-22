package store

import (
	"math"
	"testing"
	"time"
)

// TestSLARangeQueries: the report window is half-open and hour-aligned, so a
// bucket outside the month never leaks into a contractual figure, and the
// per-member counters agree with the consolidated number they feed.
func TestSLARangeQueries(t *testing.T) {
	s := openTemp(t)
	// Three aligned hours: H0 (before the window), H1 and H2 (inside).
	h1 := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	h0, h2 := h1.Add(-time.Hour), h1.Add(time.Hour)
	members := []Target{{Site: "hub", Monitor: "web"}, {Site: "edge1", Monitor: "web"}}

	for _, at := range []time.Time{h0, h1, h2} {
		for i := 0; i < 4; i++ {
			ts := at.Add(time.Duration(i) * time.Minute)
			s.InsertResult("hub", "web", ts, true, time.Millisecond, "")
			// edge1 fails its first check of every hour (3/4 per bucket).
			s.InsertResult("edge1", "web", ts, i != 0, time.Millisecond, "")
		}
	}
	if err := s.RollupHourlySince(h0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Window = [h1, h2+1h): exactly two buckets; h0 stays outside.
	from, to := h1, h2.Add(time.Hour)
	ratio, hours, err := s.ConsolidatedUptimeRange(members, from, to, "all-up")
	if err != nil {
		t.Fatal(err)
	}
	if hours != 2 {
		t.Errorf("hours = %d, want 2 (h0 outside the window)", hours)
	}
	if math.Abs(ratio-0.75) > 0.001 { // worst member: 3/4 each hour
		t.Errorf("all-up ratio = %.3f, want 0.75", ratio)
	}

	up, checks, err := s.UptimeRange("edge1", "web", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if checks != 8 || math.Abs(up-0.75) > 0.001 {
		t.Errorf("edge1 range uptime = %.3f over %d, want 0.75 over 8", up, checks)
	}

	rows, err := s.MemberBuckets(members, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 { // 2 members x 2 buckets
		t.Fatalf("bucket rows = %d, want 4", len(rows))
	}
	for _, r := range rows {
		if r.Bucket.Before(from) || !r.Bucket.Before(to) {
			t.Errorf("bucket %v leaked outside [%v, %v)", r.Bucket, from, to)
		}
	}
}

// TestIncidentsOverlapping: an incident belongs to every window it overlaps —
// including an open one, and one that started before the window.
func TestIncidentsOverlapping(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	from, to := now.Add(-24*time.Hour), now.Add(-12*time.Hour)

	// Ended before the window: excluded.
	s.OpenIncident("hub", "web", "old", now.Add(-30*time.Hour))
	s.ResolveIncident("hub", "web", now.Add(-28*time.Hour))
	// Straddles the window start: included.
	s.OpenIncident("hub", "web", "straddle", now.Add(-26*time.Hour))
	s.ResolveIncident("hub", "web", now.Add(-20*time.Hour))
	// Open, started inside the window: included.
	s.OpenIncident("hub", "web", "ongoing", now.Add(-16*time.Hour))

	incs, err := s.IncidentsOverlapping("hub", "web", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(incs) != 2 {
		t.Fatalf("overlapping incidents = %d, want 2: %+v", len(incs), incs)
	}
	if incs[0].Reason != "straddle" || incs[1].Reason != "ongoing" {
		t.Errorf("wrong incidents or order: %q, %q", incs[0].Reason, incs[1].Reason)
	}
}
