package store

import (
	"testing"
	"time"
)

// TestPerfStateFollowsTheProbe: the drift reference and a probe-level
// threshold are keyed by the probe's name, so a rename carries them and a
// delete purges them (see the table family note in monitors.go).
func TestPerfStateFollowsTheProbe(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.UpsertMonitor("www", "http", "Globex", "name: www\ntype: http\nurl: http://h\n")
	s.StartObservation("hub", "www", "sig", now, "")
	s.SaveBaseline(PerfBaseline{Site: "hub", Monitor: "www", ComputedAt: now, Samples: 96, Server: 300 * time.Millisecond})
	s.SetPerfDrift(PerfDrift{Scope: "probe", Key: "www", Pct: 30, UpdatedBy: "client", UpdatedAt: now})
	s.SetPerfDrift(PerfDrift{Scope: "group", Key: "clients/globex", Pct: 25})

	s.InsertVitals(VitalsRow{Site: "lab", Monitor: "www", Profile: "mobile", Time: now, LCP: time.Second})
	s.StartVitalsObservation("lab", "www", "mobile", "https://h/", now, "")

	if err := s.RenameMonitor("www", "www-fr"); err != nil {
		t.Fatal(err)
	}
	if b, ok, _ := s.GetBaseline("hub", "www-fr"); !ok || b.Server != 300*time.Millisecond || b.Samples != 96 {
		t.Errorf("reference not carried by the rename: %+v", b)
	}
	if _, ok, _ := s.GetBaseline("hub", "www"); ok {
		t.Error("reference left under the old name")
	}
	if d, ok, _ := s.GetPerfDrift("probe", "www-fr"); !ok || d.Pct != 30 || d.UpdatedBy != "client" {
		t.Errorf("probe threshold not carried: %+v", d)
	}

	if _, ok, _ := s.LatestVitals("www-fr"); !ok {
		t.Error("lab vitals not carried by the rename")
	}
	if _, ok, _ := s.GetVitalsState("lab", "www-fr", "mobile"); !ok {
		t.Error("vitals state not carried by the rename")
	}

	if err := s.DeleteMonitorFully("hub", "www-fr"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetBaseline("hub", "www-fr"); ok {
		t.Error("reference survived the delete")
	}
	if _, ok, _ := s.GetPerfDrift("probe", "www-fr"); ok {
		t.Error("probe threshold survived the delete")
	}
	if _, ok, _ := s.LatestVitals("www-fr"); ok {
		t.Error("lab vitals survived the delete")
	}
	if _, ok, _ := s.GetVitalsState("lab", "www-fr", "mobile"); ok {
		t.Error("vitals state survived the delete")
	}
	if _, ok, _ := s.GetPerfDrift("group", "clients/globex"); !ok {
		t.Error("a group threshold is not the probe's to delete")
	}
}

func TestPerfParamsRoundTrip(t *testing.T) {
	s := openTemp(t)
	if p, _ := s.GetPerfParams(); p.MinFloor != -1 || p.DefaultDrift != 0 {
		t.Errorf("unset params = %+v, want zero with MinFloor -1", p)
	}
	want := PerfParams{DefaultDrift: 25, Observation: 48 * time.Hour, MinSamples: 30, Recent: time.Hour,
		MinRecent: 4, MinFloor: 0, ClearPct: 70}
	if err := s.SavePerfParams(want); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetPerfParams(); got != want {
		t.Errorf("params = %+v, want %+v", got, want)
	}
}
