package store

import (
	"math"
	"testing"
	"time"
)

// TestConsolidatedUptime: a failure seen from ONE node must not read as service
// downtime under any-up/quorum — the ticket's core complaint.
func TestConsolidatedUptime(t *testing.T) {
	s := openTemp(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	members := []Target{{Site: "hub", Monitor: "web"}, {Site: "edge1", Monitor: "web"}, {Site: "edge2", Monitor: "web"}}

	// One hour, 4 checks per node: edge2 alone misses one (a transatlantic
	// timeout), the other two are perfect.
	for i := 0; i < 4; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		s.InsertResult("hub", "web", at, true, time.Millisecond, "")
		s.InsertResult("edge1", "web", at, true, time.Millisecond, "")
		s.InsertResult("edge2", "web", at, i != 0, time.Millisecond, "") // 3/4
	}
	if err := s.RollupHourlySince(base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	cases := map[string]float64{
		"any-up": 1.00, // one node up is enough → the service was available
		"quorum": 1.00, // 2 of 3 perfect → majority up throughout
		"all-up": 0.75, // strictest: the weakest member drags the service down
	}
	for policy, want := range cases {
		got, hours, err := s.ConsolidatedUptime(members, base.Add(-time.Hour), policy)
		if err != nil {
			t.Fatalf("%s: %v", policy, err)
		}
		if hours != 1 {
			t.Errorf("%s: hours = %d, want 1", policy, hours)
		}
		if math.Abs(got-want) > 0.001 {
			t.Errorf("%s: consolidated = %.3f, want %.3f", policy, got, want)
		}
	}

	// No data in the window → hours=0 (the page shows "—" rather than 0%).
	if _, hours, err := s.ConsolidatedUptime(members, time.Now().Add(time.Hour), "all-up"); hours != 0 || err != nil {
		t.Errorf("empty window: hours=%d err=%v, want 0/nil", hours, err)
	}
	// No members → no figure, no query.
	if _, hours, _ := s.ConsolidatedUptime(nil, base, "all-up"); hours != 0 {
		t.Error("no members should yield no figure")
	}

	// Several nested windows resolve in one scan and agree with the one-window
	// calls; a window starting mid-hour is rounded UP so the partial first
	// bucket (pre-window data) never leaks into the figure.
	ratios, hoursN, err := s.ConsolidatedUptimes(members,
		[]time.Time{base.Add(-time.Hour), base.Add(30 * time.Minute), time.Now().Add(time.Hour)}, "all-up")
	if err != nil {
		t.Fatal(err)
	}
	if hoursN[0] != 1 || math.Abs(ratios[0]-0.75) > 0.001 {
		t.Errorf("window 0: ratio=%.3f hours=%d, want 0.75/1", ratios[0], hoursN[0])
	}
	if hoursN[1] != 0 { // mid-hour start: the base bucket is partial → excluded
		t.Errorf("mid-hour window: hours=%d, want 0 (partial first bucket excluded)", hoursN[1])
	}
	if hoursN[2] != 0 {
		t.Errorf("future window: hours=%d, want 0", hoursN[2])
	}
}
