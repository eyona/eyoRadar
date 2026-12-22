package web

import (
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

// perfServer: two client probes with timings (acme, globex), an admin and a
// client account scoped to acme.
func perfServer(t *testing.T) (*Server, *store.Store, *http.Cookie, *http.Cookie) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	timed := func(name, grp string) config.Monitor {
		return config.Monitor{Name: name, Type: "http", URL: "http://" + name + "/", Category: "Clients", Group: grp,
			Timings: config.Duration(15 * time.Minute), CacheBust: true}
	}
	cfg := &config.Config{Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{timed("acme-web", "Acme"), timed("globex-web", "Globex")}}
	srv, err := New(func() *config.Config { return cfg }, st, newFakeProbes())
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	st.CreateUser("acme", hash, "user", time.Now())
	st.SetUserScope("acme", "clients/acme")
	now := time.Now()
	for i := 0; i < 4; i++ {
		st.InsertTiming("local", "acme-web", store.TimingRow{Time: now.Add(-time.Duration(i) * 15 * time.Minute),
			Status: 200, Server: 300 * time.Millisecond, Total: 320 * time.Millisecond, Redirects: 1})
	}
	st.StartObservation("local", "acme-web", "sig", now.Add(-3*time.Hour), "")
	return srv, st, login(t, srv, "alice", "password1"), login(t, srv, "acme", "password1")
}

func TestClientTunesItsDriftAlert(t *testing.T) {
	srv, st, _, client := perfServer(t)

	body := do(srv, "GET", "/monitor/acme-web", nil, client).Body.String()
	for _, want := range []string{"Drift alert</strong> above <strong>+20%", "· default", "every probe of clients/acme",
		"observing</span> learning the reference", "Measured through 1 redirect",
		"How this alert works", "Every 15m, each node", "unique <code>_eyoradar</code> parameter",
		"For 24h (at least 20 measurements", "last 2h (at least", "under 80% of what"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}

	// The client sets its group's threshold; it is recorded with its name.
	form := url.Values{"monitor": {"acme-web"}, "scope": {"group"}, "pct": {"35"}, "back": {"/monitor/acme-web"}}
	rec := do(srv, "POST", "/perf/threshold", form, client)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/monitor/acme-web" {
		t.Fatalf("set threshold = %d → %q", rec.Code, rec.Header().Get("Location"))
	}
	if d, ok, _ := st.GetPerfDrift("group", "clients/acme"); !ok || d.Pct != 35 || d.UpdatedBy != "acme" {
		t.Errorf("group threshold = %+v", d)
	}
	if body := do(srv, "GET", "/monitor/acme-web", nil, client).Body.String(); !strings.Contains(body, "+35%") ||
		!strings.Contains(body, "group clients/acme, set by acme") {
		t.Error("the page should show the group's threshold and who set it")
	}

	// Another client's probe is out of reach: 404, nothing stored.
	form = url.Values{"monitor": {"globex-web"}, "scope": {"probe"}, "pct": {"99"}}
	if rec := do(srv, "POST", "/perf/threshold", form, client); rec.Code != http.StatusNotFound {
		t.Errorf("out-of-scope tune = %d, want 404", rec.Code)
	}
	if _, ok, _ := st.GetPerfDrift("probe", "globex-web"); ok {
		t.Error("an out-of-scope threshold was stored")
	}
	// A foreign "back" never redirects off-site.
	form = url.Values{"monitor": {"acme-web"}, "scope": {"probe"}, "pct": {"40"}, "back": {"//evil.example"}}
	if rec := do(srv, "POST", "/perf/threshold", form, client); rec.Header().Get("Location") != "/" {
		t.Errorf("open redirect: %q", rec.Header().Get("Location"))
	}
	// Reset by the client: the observation restarts, with its name.
	do(srv, "POST", "/perf/reset", url.Values{"monitor": {"acme-web"}}, client)
	if b, _, _ := st.GetBaseline("local", "acme-web"); b.ResetBy != "acme" {
		t.Errorf("reset not recorded: %+v", b)
	}
}

func TestAdminPerfPanel(t *testing.T) {
	srv, st, admin, client := perfServer(t)
	if rec := do(srv, "GET", "/admin/perf", nil, client); rec.Code != http.StatusForbidden {
		t.Errorf("a client must not reach /admin/perf: %d", rec.Code)
	}
	body := do(srv, "GET", "/admin/perf", nil, admin).Body.String()
	if !strings.Contains(body, `name="observation" value="24h"`) || !strings.Contains(body, "acme-web") {
		t.Error("panel should show the defaults and the references")
	}
	form := url.Values{"default_drift": {"25"}, "observation": {"48h"}, "min_samples": {"30"}, "recent": {"1h"},
		"min_recent": {"4"}, "min_floor": {"15ms"}, "clear_pct": {"70"}}
	if rec := do(srv, "POST", "/admin/perf/params", form, admin); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	if p, _ := st.GetPerfParams(); p.DefaultDrift != 25 || p.Observation != 48*time.Hour || p.MinFloor != 15*time.Millisecond {
		t.Errorf("params = %+v", p)
	}
	form.Set("observation", "10m")
	rec := do(srv, "POST", "/admin/perf/params", form, admin)
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "must be between 1h and 14 days") {
		t.Error("an out-of-range observation must be refused with its reason")
	}
	if p, _ := st.GetPerfParams(); p.Observation != 48*time.Hour {
		t.Error("a refused form must not be stored")
	}
}
