package store

import (
	"testing"
	"time"
)

func TestTimings(t *testing.T) {
	s := openTemp(t)
	now := time.Now().Truncate(time.Millisecond)
	row := func(at time.Time, server time.Duration) TimingRow {
		return TimingRow{Time: at, Status: 200, Proto: "HTTP/2.0", DNS: 900 * time.Microsecond,
			Server: server, Total: server + 10*time.Millisecond, Bytes: 51200, Cache: "X-Drupal-Cache: HIT"}
	}
	for i, d := range []time.Duration{30, 40, 50} {
		if err := s.InsertTiming("paris", "site", row(now.Add(time.Duration(i-3)*15*time.Minute), d*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	// The same sample again (a hub re-polling its agent) is ignored.
	if err := s.InsertTiming("paris", "site", row(now.Add(-15*time.Minute), 50*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	s.InsertTiming("fra", "site", row(now, 99*time.Millisecond)) // another node

	got, err := s.TimingsSince("paris", "site", now.Add(-time.Hour))
	if err != nil || len(got) != 3 {
		t.Fatalf("TimingsSince = %d rows, %v", len(got), err)
	}
	if got[0].Server != 30*time.Millisecond || got[2].Server != 50*time.Millisecond {
		t.Errorf("rows not oldest-first: %v, %v", got[0].Server, got[2].Server)
	}
	if got[0].DNS != 900*time.Microsecond || got[0].Cache != "X-Drupal-Cache: HIT" || got[0].Proto != "HTTP/2.0" {
		t.Errorf("row round trip = %+v", got[0])
	}
	last, ok, err := s.LatestTiming("paris", "site")
	if err != nil || !ok || last.Server != 50*time.Millisecond {
		t.Errorf("LatestTiming = %+v, %v, %v", last, ok, err)
	}
	if _, ok, _ := s.LatestTiming("paris", "nope"); ok {
		t.Error("LatestTiming of an unmeasured probe should report none")
	}

	// Retention follows the results retention.
	if err := s.Prune(now.Add(-40*time.Minute), now.Add(-40*time.Minute), now.Add(-40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.TimingsSince("paris", "site", time.Time{}); len(got) != 2 {
		t.Errorf("after prune: %d rows, want 2", len(got))
	}
}

func TestTimingsFollowRenameAndDelete(t *testing.T) {
	s := openTemp(t)
	now := time.Now().Truncate(time.Millisecond)
	s.UpsertMonitor("site", "http", "", "name: site\ntype: http\nurl: http://h\n")
	s.InsertTiming("local", "site", TimingRow{Time: now, Status: 200})
	if err := s.RenameMonitor("site", "portal"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.LatestTiming("local", "portal"); !ok {
		t.Error("timings should follow the rename")
	}
	if _, ok, _ := s.LatestTiming("local", "site"); ok {
		t.Error("no timing should remain under the old name")
	}
	if err := s.DeleteMonitorData("local", "portal"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.LatestTiming("local", "portal"); ok {
		t.Error("deleting a probe's data should drop its timings")
	}
}
