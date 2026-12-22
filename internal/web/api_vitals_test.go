package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func vitalsServer(t *testing.T) (*Server, *store.Store, string, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{Site: "hub", Consolidation: "all-up", SiteTitle: "t", Monitors: []config.Monitor{
		{Name: "museum", Type: "http", URL: "https://www.museum.example/fr", Vitals: config.Duration(time.Hour)},
		{Name: "mx", Type: "ping", Host: "h"},
		{Name: "plain", Type: "http", URL: "https://example.org/"},
	}}
	srv, err := New(func() *config.Config { return cfg }, st, newFakeProbes())
	if err != nil {
		t.Fatal(err)
	}
	st.CreateAPIToken("lab", "eyr_lab", []string{"vitals"}, "alice", time.Now())
	st.CreateAPIToken("claude", "eyr_probes", []string{"probes"}, "alice", time.Now())
	return srv, st, "eyr_lab", "eyr_probes"
}

func TestVitalsAPI(t *testing.T) {
	srv, st, lab, probes := vitalsServer(t)

	// Scopes are separate: the probes token cannot report, the lab token cannot edit.
	if rec := apiCall(srv, "GET", "/api/vitals/targets", probes, ""); rec.Code != http.StatusForbidden {
		t.Errorf("probes token on vitals = %d", rec.Code)
	}
	if rec := apiCall(srv, "GET", "/api/admin/probes", lab, ""); rec.Code != http.StatusForbidden {
		t.Errorf("lab token on probes = %d", rec.Code)
	}

	var tg struct{ Targets []VitalsTarget }
	json.NewDecoder(apiCall(srv, "GET", "/api/vitals/targets", lab, "").Body).Decode(&tg)
	if len(tg.Targets) != 1 || tg.Targets[0].Monitor != "museum" || !tg.Targets[0].Due || tg.Targets[0].EverySeconds != 3600 {
		t.Fatalf("targets = %+v", tg.Targets)
	}

	res := `{"monitor": "museum", "profile": "mobile", "runs": 3, "lcp_ms": 2400, "cls": 0.04, "fcp_ms": 1200,
		"page_bytes": 1800000, "requests": 42, "images": 9, "image_bytes": 900000, "largest_image": "https://www.museum.example/hero.jpg",
		"largest_bytes": 420000, "no_dims": 1, "no_dims_list": ["https://www.museum.example/hero.jpg"]}`
	if rec := apiCall(srv, "POST", "/api/vitals/results", lab, res); rec.Code != http.StatusNoContent {
		t.Fatalf("result = %d %s", rec.Code, rec.Body.String())
	}
	v, ok, _ := st.LatestVitals("museum")
	if !ok || v.Site != "lab" || v.LCP != 2400*time.Millisecond || v.NoDims != 1 || len(v.NoDimsList) != 1 {
		t.Errorf("stored = %+v", v)
	}
	// Just measured: no longer due.
	json.NewDecoder(apiCall(srv, "GET", "/api/vitals/targets", lab, "").Body).Decode(&tg)
	if tg.Targets[0].Due {
		t.Error("a page measured a moment ago is not due")
	}
	// Only probes with vitals take results.
	if rec := apiCall(srv, "POST", "/api/vitals/results", lab, `{"monitor": "plain", "lcp_ms": 1}`); rec.Code != http.StatusNotFound {
		t.Errorf("result for a probe without vitals = %d", rec.Code)
	}
	if rec := apiCall(srv, "POST", "/api/vitals/results", lab, `{"monitor": "museum", "profile": "tablet"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown profile = %d", rec.Code)
	}
}

func TestVitalsSectionOnTheDetailPage(t *testing.T) {
	srv, st, lab, _ := vitalsServer(t)
	hash := mustHash(t)
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	if body := do(srv, "GET", "/monitor/museum", nil, ac).Body.String(); !strings.Contains(body, "waiting for the lab worker") {
		t.Error("before any run, the section should say it waits for the worker")
	}
	apiCall(srv, "POST", "/api/vitals/results", lab, `{"monitor": "museum", "runs": 3, "lcp_ms": 4600, "cls": 0.31,
		"page_bytes": 6800000, "no_dims": 1, "no_dims_list": ["https://www.museum.example/hero.jpg"],
		"largest_image": "https://www.museum.example/hero.jpg", "largest_bytes": 4200000}`)
	body := do(srv, "GET", "/monitor/museum", nil, ac).Body.String()
	for _, want := range []string{"Core Web Vitals", `stat bad"><span class="stat-title">LCP</span><span class="stat-value">4.60s`,
		`<span class="stat-value">0.310</span>`, "Heaviest image", "hero.jpg", "How these alerts work", "Drift alert"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}
	if body := do(srv, "GET", "/monitor/plain", nil, ac).Body.String(); strings.Contains(body, "Core Web Vitals") {
		t.Error("a probe without vitals shows no vitals section")
	}
}

func mustHash(t *testing.T) string {
	t.Helper()
	h, err := auth.HashPassword("password1")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Two workers share the pages; each is told only its own, a page stays with
// the worker that measured it, and a worker older than pagespeed 0.4 (no
// ?worker=) is "lab", as it files its results.
func TestVitalsTargetsSplitBetweenWorkers(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var mons []config.Monitor
	for _, n := range []string{"p1", "p2", "p3", "p4"} {
		mons = append(mons, config.Monitor{Name: n, Type: "http", URL: "https://" + n + ".example/", Vitals: config.Duration(time.Hour)})
	}
	cfg := &config.Config{Site: "hub", Consolidation: "all-up", SiteTitle: "t", Monitors: mons}
	srv, err := New(func() *config.Config { return cfg }, st, newFakeProbes())
	if err != nil {
		t.Fatal(err)
	}
	st.CreateAPIToken("lab", "eyr_lab", []string{"vitals"}, "alice", time.Now())
	targets := func(q string) []VitalsTarget {
		t.Helper()
		var tg struct{ Targets []VitalsTarget }
		json.NewDecoder(apiCall(srv, "GET", "/api/vitals/targets"+q, "eyr_lab", "").Body).Decode(&tg)
		return tg.Targets
	}

	// The legacy worker alone takes everything, and reports p1 with its time.
	if got := targets(""); len(got) != 4 {
		t.Fatalf("lab alone should get the 4 pages, got %d", len(got))
	}
	if rec := apiCall(srv, "POST", "/api/vitals/results", "eyr_lab", `{"site": "lab", "monitor": "p1", "lcp_ms": 1500, "took_ms": 180000}`); rec.Code != http.StatusNoContent {
		t.Fatalf("result = %d", rec.Code)
	}
	if v, _, _ := st.LatestVitals("p1"); v.Took != 3*time.Minute {
		t.Errorf("took = %s", v.Took)
	}

	// A second worker arrives: nothing moves — lab is alive and its pages stay.
	if got := targets("?worker=lab2"); len(got) != 0 {
		t.Errorf("lab2 should get nothing while lab holds every page: %+v", got)
	}

	// A new page goes to the least loaded worker: lab2.
	cfg.Monitors = append(cfg.Monitors, config.Monitor{Name: "p5", Type: "http", URL: "https://p5.example/", Vitals: config.Duration(time.Hour)})
	if got := targets("?worker=lab2"); len(got) != 1 || got[0].Monitor != "p5" || !got[0].Due {
		t.Errorf("lab2 should get the new page: %+v", got)
	}
	if got := targets("?worker=lab"); len(got) != 4 {
		t.Errorf("lab keeps its 4 pages, got %d", len(got))
	}

	// Forgetting lab sends its pages to lab2, which measures them anew.
	if err := st.DeleteLabWorker("lab"); err != nil {
		t.Fatal(err)
	}
	got := targets("?worker=lab2")
	if len(got) != 5 {
		t.Fatalf("lab2 should hold the 5 pages, got %d", len(got))
	}
	for _, tg := range got {
		if tg.Monitor == "p1" && (!tg.Due || !tg.LastMeasuredAt.IsZero()) {
			t.Errorf("p1 is new to lab2: due, never measured by it: %+v", tg)
		}
	}
}

// /admin/perf shows each worker's load and the late pages.
func TestLabWorkersOnAdminPerf(t *testing.T) {
	srv, st, lab, _ := vitalsServer(t)
	hash := mustHash(t)
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	apiCall(srv, "GET", "/api/vitals/targets", lab, "") // lab polls: museum is assigned to it
	old := time.Now().Add(-3 * time.Hour)
	st.InsertVitals(store.VitalsRow{Site: "lab", Monitor: "museum", Profile: "mobile", Time: old, Runs: 3,
		LCP: 9 * time.Second, Took: 4 * time.Minute})

	body := do(srv, "GET", "/admin/perf", nil, ac).Body.String()
	for _, want := range []string{"Lab workers", "<code>lab</code>", "late · 3h", ">4m0s<"} {
		if !strings.Contains(body, want) {
			t.Errorf("admin/perf lacks %q", want)
		}
	}
	// Forgetting the worker frees its page.
	if rec := do(srv, "POST", "/admin/perf/workers/forget", url.Values{"worker": {"lab"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("forget = %d", rec.Code)
	}
	if as, _ := st.VitalsAssignments(); len(as) != 0 {
		t.Errorf("assignments left: %v", as)
	}
}
