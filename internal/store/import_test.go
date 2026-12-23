package store

import (
	"testing"
	"time"
)

func TestImportProbe(t *testing.T) {
	s := openTemp(t)
	h0 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	p := ImportedProbe{Name: "web", Type: "http", Group: "g", YAML: "name: web\n",
		Hours: []HourStat{
			{Hour: h0, Total: 60, OK: 30, SumMS: 300, MinMS: 5, MaxMS: 20},
			{Hour: h0.Add(time.Hour), Total: 60, OK: 60, SumMS: 600, MinMS: 5, MaxMS: 20},
			{Hour: h0.Add(2 * time.Hour), Total: 60, OK: 60, SumMS: 600, MinMS: 5, MaxMS: 20}},
		Incidents: []Incident{{StartedAt: h0, ResolvedAt: h0.Add(30 * time.Minute), Reason: "down"},
			{StartedAt: h0.Add(100 * time.Minute), ResolvedAt: h0.Add(150 * time.Minute)}},
	}
	// This node measured the probe from 12:10 on: that hour and later are its own.
	if err := s.InsertResult("local", "web", h0.Add(130*time.Minute), true, time.Millisecond, ""); err != nil {
		t.Fatal(err)
	}
	dry, err := s.ImportProbe("local", p, true)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountMonitors(); n != 0 {
		t.Fatal("a dry run wrote a probe")
	}
	got, err := s.ImportProbe("local", p, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != dry || !got.Created || got.Hours != 2 || got.Incidents != 2 || !got.From.Equal(h0) {
		t.Fatalf("dry %+v, real %+v", dry, got)
	}
	if up, n, _ := s.UptimeFromRollup("local", "web", h0); n != 120 || up != 0.75 {
		t.Errorf("uptime %v over %d checks", up, n)
	}
	inc, _ := s.MonitorIncidents("local", "web", 10)
	if len(inc) != 2 || !inc[0].ResolvedAt.Equal(h0.Add(2*time.Hour)) {
		t.Errorf("an outage must stop where our own measures start: %+v", inc)
	}
	if m, _ := s.GetMonitor("web"); m.Enabled {
		t.Error("imported paused, came out active")
	}
	again, err := s.ImportProbe("local", p, false)
	if err != nil || again.Created || again.Hours != 0 || again.Incidents != 0 {
		t.Errorf("second import: %+v, %v", again, err)
	}
}
