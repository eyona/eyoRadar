package alert

import (
	"strings"
	"testing"
	"time"

	"eyoradar/internal/check"
	"eyoradar/internal/store"
)

func at(ok bool, t time.Time) check.Result {
	return check.Result{Site: "local", Monitor: "web", Time: t, OK: ok, Message: "boom"}
}

// Inside a window the probe goes down and comes back: nobody is told and no
// incident is opened.
func TestMaintenanceMutesDownAndUp(t *testing.T) {
	st, cfg, fake := testSetup(t) // threshold 3
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	e.SetMaintenance([]store.Maintenance{{Monitor: "web", Start: t0, End: t0.Add(time.Hour)}})
	for i := 1; i <= 5; i++ {
		e.Process(at(false, t0.Add(time.Duration(i)*time.Minute)))
	}
	e.Process(at(true, t0.Add(6*time.Minute)))
	time.Sleep(50 * time.Millisecond)
	if fake.count() != 0 {
		t.Fatalf("alert under maintenance: %v", fake.sent)
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("incident opened under maintenance")
	}
	if got := e.MonitorStatus("web"); got != "up on local" {
		t.Errorf("status = %q", got)
	}
	// After the window, the probe alerts as usual.
	for i := 1; i <= 3; i++ {
		e.Process(at(false, t0.Add(time.Hour+time.Duration(i)*time.Minute)))
	}
	if sent := fake.waitSent(t, 1); !strings.Contains(sent[0], "DOWN: [local] web") {
		t.Errorf("after the window: %q", sent[0])
	}
}

// Still down when the window ends: the DOWN goes out with the first result
// after it, and the incident starts there.
func TestMaintenanceEndsOnADownProbe(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	end := t0.Add(time.Hour)
	e.SetMaintenance([]store.Maintenance{{Monitor: "web", Start: t0, End: end}})
	for i := 1; i <= 4; i++ {
		e.Process(at(false, t0.Add(time.Duration(i)*time.Minute)))
	}
	if got := e.MonitorStatus("web"); got != "DOWN on local" {
		t.Errorf("status = %q", got)
	}
	e.Process(at(false, end.Add(time.Minute)))
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "DOWN: [local] web") || !strings.Contains(sent[0], "still down after the maintenance window") {
		t.Errorf("end of window = %q", sent[0])
	}
	start, open, _ := st.OpenIncidentStart("local", "web")
	if !open || !start.Equal(end.Add(time.Minute).Truncate(time.Millisecond)) {
		t.Errorf("incident start = %v (open %v), want the first result after the window", start, open)
	}
	e.Process(at(true, end.Add(2*time.Minute)))
	if sent := fake.waitSent(t, 2); !strings.Contains(sent[1], "UP: [local] web") {
		t.Errorf("recovery = %q", sent[1])
	}
}

// A probe already down when the window opens: its reminders are muted, and its
// recovery inside the window resolves the incident without a message.
func TestMaintenanceOverAnOpenIncident(t *testing.T) {
	st, cfg, fake := testSetup(t)
	cfg.Defaults.Realert = 0
	cfg.Monitors[0].Realert = 1 // a reminder at every result
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	for i := 1; i <= 3; i++ {
		e.Process(at(false, t0.Add(time.Duration(i)*time.Minute)))
	}
	fake.waitSent(t, 1)
	e.SetMaintenance([]store.Maintenance{{Monitor: "web", Start: t0.Add(10 * time.Minute), End: t0.Add(time.Hour)}})
	e.Process(at(false, t0.Add(11*time.Minute)))
	e.Process(at(true, t0.Add(12*time.Minute)))
	time.Sleep(50 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatalf("messages under maintenance: %v", fake.sent)
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("the incident should be resolved")
	}
}

func TestNotifyPerfMuted(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	e.SetMaintenance([]store.Maintenance{{Monitor: "web", Start: now.Add(-time.Minute), End: now.Add(time.Hour)}})
	e.NotifyPerf("web", "[eyoRadar] PERF DRIFT: [local] web", "slower")
	e.NotifyMaintenance("web", "[eyoRadar] MAINTENANCE: web", "for 1h")
	sent := fake.waitSent(t, 1)
	time.Sleep(50 * time.Millisecond)
	if fake.count() != 1 || !strings.Contains(sent[0], "MAINTENANCE") {
		t.Fatalf("sent = %v", fake.sent)
	}
}
