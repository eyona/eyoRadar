package store

import (
	"errors"
	"testing"
	"time"
)

func TestMaintenanceLifecycle(t *testing.T) {
	s := openTemp(t)
	now := time.Now().Truncate(time.Second)
	m, err := s.StartMaintenance("web", "alice", "upgrade", now, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartMaintenance("web", "bob", "again", now.Add(time.Minute), now.Add(time.Hour)); !errors.Is(err, ErrMaintenanceActive) {
		t.Fatalf("second window over a running one: %v", err)
	}
	if _, err := s.StartMaintenance("other", "bob", "", now, now.Add(6*time.Hour)); err != nil {
		t.Fatalf("another probe is independent: %v", err)
	}
	got, ok, err := s.ActiveMaintenance("web", now.Add(time.Hour))
	if err != nil || !ok || got.ID != m.ID || got.CreatedBy != "alice" || got.Reason != "upgrade" {
		t.Fatalf("active = %+v, %v, %v", got, ok, err)
	}

	// Extend, then end early.
	if ok, err := s.SetMaintenanceEnd(m.ID, now.Add(4*time.Hour), "", now.Add(time.Hour)); !ok || err != nil {
		t.Fatalf("extend: %v, %v", ok, err)
	}
	if got, _, _ := s.ActiveMaintenance("web", now.Add(3*time.Hour)); got.ID != m.ID {
		t.Fatal("extension not applied")
	}
	end := now.Add(90 * time.Minute)
	if ok, err := s.SetMaintenanceEnd(m.ID, end, "bob", end); !ok || err != nil {
		t.Fatalf("end: %v, %v", ok, err)
	}
	if _, ok, _ := s.ActiveMaintenance("web", end); ok {
		t.Fatal("still active after its end")
	}
	// An ended window cannot be reopened by a stale form.
	if ok, _ := s.SetMaintenanceEnd(m.ID, end.Add(time.Hour), "", end.Add(time.Minute)); ok {
		t.Fatal("an ended window was extended")
	}

	// Its end is announced once.
	due, err := s.MaintenanceToAnnounce(end.Add(time.Second))
	if err != nil || len(due) != 1 || due[0].ID != m.ID || due[0].EndedBy != "bob" {
		t.Fatalf("to announce = %+v, %v", due, err)
	}
	if err := s.MarkMaintenanceAnnounced(m.ID); err != nil {
		t.Fatal(err)
	}
	if due, _ := s.MaintenanceToAnnounce(end.Add(time.Second)); len(due) != 0 {
		t.Fatalf("announced twice: %+v", due)
	}
}

// Checks inside a window count for nothing: neither the raw uptime nor the
// rollup the 30d, 1y and SLA figures read.
func TestMaintenanceExcludedFromUptime(t *testing.T) {
	s := openTemp(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	for i := 0; i < 60; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		ok := i < 20 || i >= 40 // down from minute 20 to 39
		s.InsertResult("hub", "web", at, ok, 10*time.Millisecond, "")
		s.InsertResult("edge1", "web", at, ok, 10*time.Millisecond, "")
	}
	before, n, _ := s.UptimeSince("hub", "web", base)
	if n != 60 || before > 0.67 {
		t.Fatalf("before the window: %v over %d", before, n)
	}
	// The window covers the outage. Inserted directly: a window opened by the
	// app always starts now.
	if _, err := s.db.Exec(`INSERT INTO maintenance (monitor, started_at, ends_at, created_by) VALUES (?, ?, ?, ?)`,
		"web", base.Add(20*time.Minute).UnixMilli(), base.Add(40*time.Minute).UnixMilli(), "alice"); err != nil {
		t.Fatal(err)
	}
	for _, site := range []string{"hub", "edge1"} {
		up, n, err := s.UptimeSince(site, "web", base)
		if err != nil || up != 1 || n != 40 {
			t.Errorf("%s raw uptime = %v over %d, %v; want 1 over 40", site, up, n, err)
		}
	}
	if err := s.RollupHourlySince(base); err != nil {
		t.Fatal(err)
	}
	up, n, err := s.UptimeFromRollup("hub", "web", base)
	if err != nil || up != 1 || n != 40 {
		t.Errorf("rollup uptime = %v over %d, %v; want 1 over 40", up, n, err)
	}
	// Another probe is untouched.
	s.InsertResult("hub", "db", base.Add(25*time.Minute), false, 0, "down")
	if up, n, _ := s.UptimeSince("hub", "db", base); up != 0 || n != 1 {
		t.Errorf("other probe = %v over %d", up, n)
	}
}
