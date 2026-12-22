package store

import (
	"errors"
	"testing"
	"time"
)

func TestDeleteMonitorData(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.InsertResult("local", "web", now, false, time.Millisecond, "boom")
	s.OpenIncident("local", "web", "boom", now)
	s.InsertResult("local", "db", now, true, time.Millisecond, "") // must survive

	if err := s.DeleteMonitorData("local", "web"); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.RecentResults("local", "web", 10); len(rows) != 0 {
		t.Errorf("web results not purged: %d", len(rows))
	}
	if open, _ := s.HasOpenIncident("local", "web"); open {
		t.Error("web incident not purged")
	}
	if rows, _ := s.RecentResults("local", "db", 10); len(rows) != 1 {
		t.Error("db results should be untouched")
	}
}

func TestMonitorCRUD(t *testing.T) {
	s := openTemp(t)

	if n, _ := s.CountMonitors(); n != 0 {
		t.Fatalf("fresh db has %d monitors", n)
	}

	// Import-if-absent seeds once.
	inserted, err := s.ImportMonitorIfAbsent("web", "http", "Public", "name: web\ntype: http\n")
	if err != nil || !inserted {
		t.Fatalf("first import: inserted=%v err=%v", inserted, err)
	}
	inserted, _ = s.ImportMonitorIfAbsent("web", "http", "Public", "changed")
	if inserted {
		t.Error("second import should not re-insert")
	}
	m, err := s.GetMonitor("web")
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != "http" || m.Group != "Public" || !m.Enabled {
		t.Errorf("monitor = %+v", m)
	}

	// Upsert updates in place (position preserved) and adds new ones.
	if err := s.UpsertMonitor("web", "http", "Priv", "name: web\ntype: http\nurl: x\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertMonitor("db", "postgres", "", "name: db\ntype: postgres\n"); err != nil {
		t.Fatal(err)
	}
	m, _ = s.GetMonitor("web")
	if m.Group != "Priv" {
		t.Errorf("group after upsert = %q", m.Group)
	}
	list, _ := s.ListMonitors()
	if len(list) != 2 {
		t.Fatalf("list = %d monitors", len(list))
	}
	if list[0].Name != "web" || list[1].Name != "db" { // ordered by position
		t.Errorf("order = %v", []string{list[0].Name, list[1].Name})
	}

	// Enable/disable.
	if err := s.SetMonitorEnabled("web", false); err != nil {
		t.Fatal(err)
	}
	m, _ = s.GetMonitor("web")
	if m.Enabled {
		t.Error("web should be disabled")
	}

	// Delete.
	if err := s.DeleteMonitor("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMonitor("web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted monitor lookup err = %v", err)
	}
	if err := s.DeleteMonitor("ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting missing monitor err = %v", err)
	}
}
