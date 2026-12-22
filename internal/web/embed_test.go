package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func embedServer(t *testing.T, e store.Embed) (*Server, *store.Store) {
	t.Helper()
	cfg := &config.Config{Site: "hub", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Hour)}},
		Monitors: []config.Monitor{{Name: "secret-web", Type: "http", URL: "http://10.0.0.1"}, {Name: "secret-mail", Type: "smtp"}},
		Services: []config.Service{{Name: "secret-svc", Members: []config.ServiceMember{{Site: "hub", Monitor: "secret-web"}, {Site: "edge", Monitor: "secret-web"}}}},
	}
	srv, st := newTestServer(t, cfg)
	if e.Look == "" {
		e.Look, e.Colors = "panel", "dark"
	}
	if e.Lang == "" {
		e.Lang = "en"
	}
	e.Slug, e.Title, e.Enabled = "home", "Status", true
	if err := st.CreateEmbed(e, time.Now()); err != nil {
		t.Fatal(err)
	}
	return srv, st
}

// Only a module may be framed, and only by the sites it names.
func TestEmbedFraming(t *testing.T) {
	srv, st := embedServer(t, store.Embed{Origins: []string{"https://example.com"}, Accent: "#4ade80"})
	rec := do(srv, "GET", "/embed/home", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("module = %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.HasSuffix(csp, "frame-ancestors 'self' https://example.com") || rec.Header().Get("X-Frame-Options") != "" {
		t.Errorf("csp = %q, x-frame-options = %q", csp, rec.Header().Get("X-Frame-Options"))
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("a module sets no cookie")
	}
	if !strings.Contains(rec.Body.String(), "--accent: #4ade80") {
		t.Error("the accent is lost")
	}

	// no site named: nobody but this node (the admin preview)
	e, _ := st.GetEmbed("home")
	e.Origins = nil
	st.UpdateEmbed(e)
	srv.embeds.forget("home")
	if csp := do(srv, "GET", "/embed/home", nil, nil).Header().Get("Content-Security-Policy"); !strings.HasSuffix(csp, "frame-ancestors 'self'") {
		t.Errorf("without a site: %q", csp)
	}

	// disabled, unknown, and every other page: refused
	e.Enabled = false
	st.UpdateEmbed(e)
	srv.embeds.forget("home")
	for _, path := range []string{"/embed/home", "/embed/nope", "/login"} {
		rec := do(srv, "GET", path, nil, nil)
		if rec.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "'none'") {
			t.Errorf("%s may be framed", path)
		}
		if strings.HasPrefix(path, "/embed/") && rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rec.Code)
		}
	}
}

func TestEmbedStates(t *testing.T) {
	now := time.Now()
	row := func(target string) []store.EmbedRow {
		return []store.EmbedRow{{Label: "web", Detail: "nginx", Target: target}}
	}
	fail := func(st *store.Store, site string, ago time.Duration) {
		st.InsertResult(site, "secret-web", now.Add(-ago-time.Minute), true, time.Millisecond, "")
		st.InsertResult(site, "secret-web", now.Add(-ago), false, 0, "dial tcp 10.0.0.1: refused")
		st.InsertResult(site, "secret-web", now, false, 0, "dial tcp 10.0.0.1: refused")
	}
	ok := func(st *store.Store, site string) {
		st.InsertResult(site, "secret-web", now, true, time.Millisecond, "")
	}
	for _, c := range []struct {
		name, target, want, headline string
		seed                         func(st *store.Store)
	}{
		{"up", "probe:secret-web", "ok", "All systems operational", func(st *store.Store) { ok(st, "hub") }},
		{"no result yet", "probe:secret-web", "unknown", "Data unavailable", func(st *store.Store) {}},
		{"old result", "probe:secret-web", "unknown", "Data unavailable", func(st *store.Store) {
			st.InsertResult("hub", "secret-web", now.Add(-time.Hour), true, time.Millisecond, "")
		}},
		{"down for 10 min", "probe:secret-web", "ok", "All systems operational", func(st *store.Store) { fail(st, "hub", 10*time.Minute) }},
		{"down for 16 min", "probe:secret-web", "down", "Service disruption", func(st *store.Store) { fail(st, "hub", 16*time.Minute) }},
		{"an incident older than the results kept", "probe:secret-web", "down", "Service disruption", func(st *store.Store) {
			st.InsertResult("hub", "secret-web", now, false, 0, "x")
			st.OpenIncident("hub", "secret-web", "x", now.Add(-time.Hour))
		}},
		{"service, one member down", "service:secret-svc", "down", "Service disruption", func(st *store.Store) {
			fail(st, "edge", 20*time.Minute)
			ok(st, "hub")
		}},
		{"nothing measures it", "probe:gone", "", "Data unavailable", func(st *store.Store) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, st := embedServer(t, store.Embed{Rows: row(c.target), ConfirmMin: 15, Uptime: true})
			c.seed(st)
			body := do(srv, "GET", "/embed/home", nil, nil).Body.String()
			if !strings.Contains(body, c.headline) {
				t.Errorf("want headline %q in %s", c.headline, body)
			}
			if c.want == "" && strings.Contains(body, "<li class") || c.want != "" && !strings.Contains(body, `<li class="`+c.want+`"`) {
				t.Errorf("want line %q in %s", c.want, body)
			}
			for _, leak := range []string{"secret", "10.0.0.1", "refused", "edge"} {
				if strings.Contains(body, leak) {
					t.Errorf("the module leaks %q", leak)
				}
			}
		})
	}
}

func TestEmbedStateMaintenanceAndQuorum(t *testing.T) {
	srv, st := embedServer(t, store.Embed{})
	now := time.Now()
	two := []store.Target{{Site: "hub", Monitor: "secret-web"}, {Site: "edge", Monitor: "secret-web"}}
	for _, site := range []string{"hub", "edge"} {
		st.InsertResult(site, "secret-web", now, false, 0, "x")
	}
	st.OpenIncident("hub", "secret-web", "x", now.Add(-time.Hour))
	st.OpenIncident("edge", "secret-web", "x", now.Add(-5*time.Minute))
	// any-up: the service is down since the SECOND member fell, 5 minutes ago
	srv.conf().Consolidation = "any-up"
	if got, _ := srv.embedState(two, 15*time.Minute, now); got != "ok" {
		t.Errorf("any-up, last member down for 5 min = %q, want ok", got)
	}
	if got, _ := srv.embedState(two, 3*time.Minute, now); got != "down" {
		t.Errorf("any-up past the delay = %q, want down", got)
	}
	srv.maintActive = func(string, time.Time) bool { return true }
	if got, _ := srv.embedState(two, 0, now); got != "maint" {
		t.Errorf("under maintenance = %q", got)
	}
}

func TestEmbedUptimeRoundsDown(t *testing.T) {
	srv, st := embedServer(t, store.Embed{Lang: "fr", Uptime: true, Rows: []store.EmbedRow{{Label: "web", Target: "probe:secret-web"}}})
	at := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	for i := range 3 { // an hour at 1/3, then one at 100 %: 66.666…
		st.InsertResult("hub", "secret-web", at.Add(time.Duration(i)*time.Minute), i == 0, time.Millisecond, "")
	}
	st.InsertResult("hub", "secret-web", time.Now(), true, time.Millisecond, "")
	if err := st.RollupHourlySince(at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	body := do(srv, "GET", "/embed/home", nil, nil).Body.String()
	if !strings.Contains(body, "Disponibilité 30 j : 66,66 %") || !strings.Contains(body, "Tout est opérationnel") {
		t.Errorf("french module: %s", body)
	}
}

func TestParseOrigins(t *testing.T) {
	got, err := parseOrigins("https://Example.com/\nhttps://www.example.com:8443 https://example.com\nhttp://localhost:8080")
	if err != nil || strings.Join(got, " ") != "https://example.com https://www.example.com:8443 http://localhost:8080" {
		t.Errorf("origins = %v, %v", got, err)
	}
	for _, bad := range []string{"example.com", "http://example.com", "https://*.example.com", "*", "https://example.com/page", "https://example.com;script-src",
		"https://a@example.com", "https://example.com?x", "javascript:alert(1)", "https://", "'self'", "https://example.com:99999"} {
		if got, err := parseOrigins(bad); err == nil {
			t.Errorf("%q accepted as %v", bad, got)
		}
	}
}

func TestEmbedAdminFlow(t *testing.T) {
	probes := newFakeProbes()
	probes.Apply("name: api\ntype: http\nurl: http://x\n", "")
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	if rec := do(srv, "GET", "/admin/embeds", nil, nil); rec.Code == http.StatusOK {
		t.Error("the admin list is open to anyone")
	}
	if rec := do(srv, "POST", "/admin/embeds/create", url.Values{"slug": {"home"}, "title": {"Status"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("create = %d", rec.Code)
	}
	form := url.Values{"slug": {"home"}, "title": {"Status"}, "origins": {"https://example.com"}, "look": {"terminal"}, "colors": {"light"},
		"lang": {"fr"}, "accent": {"#4ADE80"}, "confirm_min": {"15"}, "uptime": {"1"}, "enabled": {"1"},
		"label": {"web", ""}, "detail": {"nginx", ""}, "target": {"probe:api", ""}}
	do(srv, "GET", "/embed/home", nil, nil) // cached: the save must show at once
	if rec := do(srv, "POST", "/admin/embeds/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body)
	}
	if body := do(srv, "GET", "/embed/home", nil, nil).Body.String(); !strings.Contains(body, `class="look-terminal colors-light"`) || !strings.Contains(body, ">nginx<") {
		t.Errorf("module after save: %s", body)
	}
	if body := do(srv, "GET", "/embed/home?colors=dark", nil, nil).Body.String(); !strings.Contains(body, "colors-dark") {
		t.Error("the site cannot pick its colors")
	}
	form.Set("origins", "https://*.example.com")
	form.Set("title", "Changed")
	rec := do(srv, "POST", "/admin/embeds/save", form, ac)
	if !strings.Contains(rec.Body.String(), "Not saved") || !strings.Contains(rec.Body.String(), "https://*.example.com") {
		t.Error("a wildcard must be refused, the input kept")
	}
	if e, _ := st.GetEmbed("home"); e.Title != "Status" || len(e.Rows) != 1 {
		t.Errorf("stored module = %+v", e)
	}
	do(srv, "POST", "/admin/embeds/delete", url.Values{"slug": {"home"}}, ac)
	if rec := do(srv, "GET", "/embed/home", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted module = %d", rec.Code)
	}
}
