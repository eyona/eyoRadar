package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func TestCleanupOrphans(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.UpsertMonitor("web", "http", "", "name: web\ntype: http\n") // known probe
	now := time.Now()
	st.InsertResult("edge1", "web", now, true, time.Millisecond, "")
	st.InsertResult("edge1", "ns6", now, false, time.Millisecond, "timeout") // orphan (no monitor row)
	st.OpenIncident("edge1", "ns6", "timeout", now)

	cleanupOrphans(st, "edge1")

	if rows, _ := st.RecentResults("edge1", "ns6", 10); len(rows) != 0 {
		t.Errorf("orphan ns6 results not cleaned: %d", len(rows))
	}
	if open, _ := st.HasOpenIncident("edge1", "ns6"); open {
		t.Error("orphan ns6 incident not cleaned")
	}
	if rows, _ := st.RecentResults("edge1", "web", 10); len(rows) != 1 {
		t.Error("known probe web should be untouched")
	}
}

func TestReapAbsentAgentMonitors(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := &registry{}
	reg.cur.Store(&config.Config{Agents: []config.Agent{
		{Site: "edge2", StaleAfter: config.Duration(time.Minute)},
	}})

	now := time.Now()
	// web: still reported, fresh — keep.
	st.InsertResult("edge2", "web", now, true, time.Millisecond, "")
	// mx: absent from payload and stale (older than the 1m grace) — reap.
	st.InsertResult("edge2", "mx", now.Add(-10*time.Minute), false, time.Millisecond, "timeout")
	st.OpenIncident("edge2", "mx", "timeout", now.Add(-10*time.Minute))
	// dns: absent but still fresh (within grace) — keep, may be a restart blip.
	st.InsertResult("edge2", "dns", now.Add(-10*time.Second), false, time.Millisecond, "timeout")

	reapAbsentAgentMonitors(st, reg, "edge2", map[string]struct{}{"web": {}})

	if rows, _ := st.RecentResults("edge2", "mx", 10); len(rows) != 0 {
		t.Errorf("stale absent mx not reaped: %d rows", len(rows))
	}
	if open, _ := st.HasOpenIncident("edge2", "mx"); open {
		t.Error("mx incident should be resolved by reaping")
	}
	if rows, _ := st.RecentResults("edge2", "web", 10); len(rows) != 1 {
		t.Error("reported monitor web must be untouched")
	}
	if rows, _ := st.RecentResults("edge2", "dns", 10); len(rows) != 1 {
		t.Error("recently-absent dns must be kept (within grace)")
	}
}

func TestDeriveAutoServices(t *testing.T) {
	known := map[string]int{"hub": 0, "edge1": 1, "hetzner": 2, "core01": 3} // node order
	targets := []store.Target{
		{Site: "core01", Monitor: "web"},
		{Site: "edge1", Monitor: "web"},
		{Site: "local", Monitor: "web"}, // retired site label → must be ignored
		{Site: "core01", Monitor: "db"}, // single site → no auto-service
		{Site: "edge1", Monitor: "api"},
		{Site: "hetzner", Monitor: "api"},
	}

	t.Run("groups same-named probes across configured sites only", func(t *testing.T) {
		got := deriveAutoServices(nil, targets, known)
		names := map[string][]string{}
		for _, sv := range got {
			if !sv.Auto {
				t.Errorf("service %q should be marked auto", sv.Name)
			}
			for _, m := range sv.Members {
				names[sv.Name] = append(names[sv.Name], m.Site)
			}
		}
		if len(got) != 2 { // web (2 sites) + api (2 sites); db excluded
			t.Fatalf("got %d auto-services: %v", len(got), names)
		}
		if len(names["web"]) != 2 || names["web"][0] != "edge1" || names["web"][1] != "core01" {
			t.Errorf("web members = %v (want node order edge1, core01; 'local' excluded)", names["web"])
		}
		if _, ok := names["db"]; ok {
			t.Error("db should not be auto-consolidated (single site)")
		}
	})

	t.Run("explicit service takes precedence", func(t *testing.T) {
		explicit := []config.Service{{Name: "web", Members: []config.ServiceMember{{Site: "core01", Monitor: "web"}}}}
		got := deriveAutoServices(explicit, targets, known)
		for _, sv := range got {
			if sv.Name == "web" {
				t.Error("web has an explicit service; no auto-service should be derived")
			}
		}
		if len(got) != 1 || got[0].Name != "api" {
			t.Errorf("got %+v, want only api", got)
		}
	})
}

// TestBuildEffectiveAppliesAlertRoutes: a route stored in the database reaches
// the effective config, so probes without their own list alert its channels.
func TestBuildEffectiveAppliesAlertRoutes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.SaveSettings(store.Settings{SiteTitle: "t", Consolidation: "all-up", DefaultAlerts: []string{"ops"}})
	st.UpsertAlert(store.AlertRow{Name: "ops", Type: "freemobile", Username: "1", Password: "2"})
	st.UpsertAlert(store.AlertRow{Name: "slack-globex", URL: "generic://example.com"})
	st.UpsertAlertRoute(store.AlertRouteRow{Selector: "clients/globex", Alerts: []string{"slack-globex"}})
	st.UpsertMonitor("www", "http", "Globex", "name: www\ntype: http\nurl: http://h\ncategory: Clients\ngroup: Globex\n")
	st.UpsertMonitor("mx", "ping", "Mail", "name: mx\ntype: ping\nhost: h\n")

	r := &registry{node: &config.Config{Site: "local"}, st: st}
	eff, err := r.buildEffective()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range eff.Monitors {
		got[m.Name] = strings.Join(m.Alerts, ",")
	}
	if got["www"] != "ops,slack-globex" || got["mx"] != "ops" {
		t.Errorf("effective alerts = %v, want www ops,slack-globex and mx ops", got)
	}
}

// An agent runs the pushed YAML, so its own type and name must be the ones
// checked: a postgres probe announced as http is refused, and the probe
// already there is kept as it was, history included.
func TestReconcileRefusesAMismatchedYAML(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	const good = "name: web\ntype: http\nurl: http://h\n"
	st.UpsertManagedMonitor("web", "http", "", good)
	r := &registry{node: &config.Config{Site: "edge"}, st: st}
	r.cur.Store(&config.Config{Site: "edge"})
	err = r.ReconcileManaged([]api.ProbeDef{
		{Name: "web", Type: "http", YAML: "name: web\ntype: postgres\ndsn: postgres://u:p@10.0.0.1/db\n"},
		{Name: "other", Type: "http", YAML: "name: local-db\ntype: http\nurl: http://h\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := st.GetMonitor("web"); err != nil || m.YAML != good {
		t.Errorf("web = %+v, %v; want it kept unchanged", m, err)
	}
	if _, err := st.GetMonitor("other"); err == nil {
		t.Error("a probe whose YAML names another was stored")
	}
}

// A pushed probe a local one shadows is logged once, not at every check-in;
// once the clash is gone, a new one is logged again.
func TestReconcileLogsAShadowedProbeOnce(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.UpsertMonitor("support", "http", "", "name: support\ntype: http\nurl: http://local\n")
	r := &registry{node: &config.Config{Site: "edge"}, st: st}
	r.cur.Store(&config.Config{Site: "edge"})

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	warned := func() int { return strings.Count(logs.String(), "skipping master-assigned probe") }

	pushed := []api.ProbeDef{{Name: "support", Type: "http", YAML: "name: support\ntype: http\nurl: http://hub\n"}}
	for i := 0; i < 3; i++ {
		if err := r.ReconcileManaged(pushed); err != nil {
			t.Fatal(err)
		}
	}
	if warned() != 1 {
		t.Fatalf("logged %d times over 3 check-ins, want 1", warned())
	}
	r.ReconcileManaged(nil) // the hub stops assigning it
	r.ReconcileManaged(pushed)
	if warned() != 2 {
		t.Fatalf("logged %d times, want a second one after the clash came back", warned())
	}
	if m, _ := st.GetMonitor("support"); !strings.Contains(m.YAML, "http://local") {
		t.Errorf("the local probe was replaced: %q", m.YAML)
	}
}
