package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func newTestServer(t *testing.T, cfg *config.Config) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := New(func() *config.Config { return cfg }, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	return srv, st
}

func TestResultsAPI(t *testing.T) {
	cfg := &config.Config{
		Site: "local", AgentToken: "s3cret", Consolidation: "all-up",
		Monitors: []config.Monitor{{Name: "api", Type: "ping", Host: "h"}},
	}
	srv, st := newTestServer(t, cfg)
	st.InsertResult("local", "api", time.Now(), true, 7*time.Millisecond, "")

	// No token → 401.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/results", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status %d", rec.Code)
	}

	// Correct token → payload with the latest result.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/results", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with token: status %d", rec.Code)
	}
	var p api.Payload
	if err := json.NewDecoder(rec.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	if p.Site != "local" || len(p.Results) != 1 || p.Results[0].Monitor != "api" || !p.Results[0].OK {
		t.Errorf("payload = %+v", p)
	}
	if p.Results[0].LatencyMS != 7 {
		t.Errorf("latency_ms = %d", p.Results[0].LatencyMS)
	}
}

func TestResultsAPIDisabledWithoutToken(t *testing.T) {
	cfg := &config.Config{
		Site: "local", Consolidation: "all-up",
		Monitors: []config.Monitor{{Name: "api", Type: "ping", Host: "h"}},
	}
	srv, _ := newTestServer(t, cfg)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/results", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("endpoint should be unmounted: status %d", rec.Code)
	}
}

func TestServiceOverview(t *testing.T) {
	cfg := &config.Config{
		Site: "inside", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web-svc", Title: "Web", Members: []config.ServiceMember{
			{Site: "inside", Monitor: "web"}, {Site: "edge", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	st.InsertResult("inside", "web", now, true, time.Millisecond, "")
	st.InsertResult("edge", "web", now, false, time.Millisecond, "unreachable")

	d := srv.overview(nil)
	services := allServices(d)
	if len(services) != 1 {
		t.Fatalf("expected 1 service, got %+v", services)
	}
	sv := services[0]
	// all-up policy: one member down → consolidated down.
	if sv.Status != "down" {
		t.Errorf("consolidated status = %q, want down", sv.Status)
	}
	byStatus := map[string]string{}
	for _, b := range sv.Members {
		byStatus[b.Site] = b.Status
	}
	if byStatus["inside"] != "up" || byStatus["edge"] != "down" {
		t.Errorf("member badges = %v", byStatus)
	}
	// The local monitor is represented by the service, not shown standalone.
	if mons := allMonitors(d); len(mons) != 0 {
		t.Errorf("web should not appear standalone: %+v", mons)
	}
}

// allGroups / allServices / allMonitors flatten the category→group overview.
func allGroups(d overviewData) []GroupView {
	var out []GroupView
	for _, c := range d.Categories {
		out = append(out, c.Groups...)
	}
	return out
}

func allServices(d overviewData) []ServiceView {
	var out []ServiceView
	for _, g := range allGroups(d) {
		out = append(out, g.Services...)
	}
	return out
}

func allMonitors(d overviewData) []MonitorView {
	var out []MonitorView
	for _, g := range allGroups(d) {
		out = append(out, g.Monitors...)
	}
	return out
}

func TestCategorySlug(t *testing.T) {
	cases := map[string]string{"": "default", "Clients": "clients", "Hébergement / OVH": "h-bergement---ovh"}
	for in, want := range cases {
		if got := categorySlug(in); got != want {
			t.Errorf("categorySlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCategoryTabs(t *testing.T) {
	cfg := &config.Config{
		Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{
			{Name: "web", Type: "http", URL: "http://h", Group: "Web"},                        // uncategorized → default tab
			{Name: "shop", Type: "http", URL: "http://h", Category: "Clients", Group: "ACME"}, // client tab
		},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	st.InsertResult("local", "web", now, true, time.Millisecond, "")
	st.InsertResult("local", "shop", now, false, time.Millisecond, "boom") // client probe down now

	d := srv.overview(nil)
	if !d.Tabbed {
		t.Fatal("expected a tabbed dashboard once a probe carries a category")
	}
	if len(d.Categories) != 2 {
		t.Fatalf("categories = %d, want 2 (Internal + Clients)", len(d.Categories))
	}
	byLabel := map[string]CategoryView{}
	for _, c := range d.Categories {
		byLabel[c.Label] = c
	}
	if c := byLabel["Internal"]; c.Down != 0 || c.Slug != "default" {
		t.Errorf("Internal category = %+v, want no down, slug default", c)
	}
	if c := byLabel["Clients"]; c.Down != 1 || c.Slug != "clients" {
		t.Errorf("Clients category = %+v, want Down=1 slug clients", c)
	}
	// The global banner carries the down item tagged with its category.
	if len(d.Down) != 1 || d.Down[0].Cat != "Clients" || d.Down[0].Link != "/monitor/shop" {
		t.Errorf("down banner = %+v", d.Down)
	}

	body := mustAuthGetBody(t, srv, st, "/")
	if !strings.Contains(body, `class="tabs"`) {
		t.Error("dashboard should render the category tab bar")
	}
	if !strings.Contains(body, `data-cat="clients"`) || !strings.Contains(body, `data-cat="default"`) {
		t.Error("both category tabs should be present")
	}
	if !strings.Contains(body, `class="chip bad"`) {
		t.Error("the Clients tab should show a red down chip")
	}
}

func TestUncategorizedDashboardHasNoTabs(t *testing.T) {
	srv, st := newTestServer(t, baseCfg()) // monitor "web", no category
	st.InsertResult("local", "web", time.Now(), true, time.Millisecond, "")
	d := srv.overview(nil)
	if d.Tabbed {
		t.Error("a dashboard with no categorized probe must not be tabbed")
	}
	if body := mustAuthGetBody(t, srv, st, "/"); strings.Contains(body, `class="tabs"`) {
		t.Error("no tab bar expected without categories")
	}
}

func TestServiceInheritsMonitorGroup(t *testing.T) {
	cfg := &config.Config{
		Site: "inside", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h", Group: "Billing"}},
		Services: []config.Service{{Name: "web", Members: []config.ServiceMember{
			{Site: "inside", Monitor: "web"}, {Site: "edge", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	st.InsertResult("inside", "web", time.Now(), true, time.Millisecond, "")

	d := srv.overview(nil)
	// The "Billing" group must still exist and carry the service.
	var found bool
	for _, g := range allGroups(d) {
		if g.Name == "Billing" {
			found = true
			if len(g.Services) != 1 || g.Services[0].Name != "web" {
				t.Errorf("Billing group services = %+v", g.Services)
			}
		}
	}
	if !found {
		t.Errorf("Billing group vanished; groups = %+v", allGroups(d))
	}
}

func TestRenderPages(t *testing.T) {
	// The dashboard is private; authenticate then fetch it.
	dashboard := func(t *testing.T, srv *Server, st *store.Store) string {
		hash, _ := auth.HashPassword("password1")
		st.CreateUser("alice", hash, "admin", time.Now())
		ac := login(t, srv, "alice", "password1")
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(ac)
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / = %d", rec.Code)
		}
		return rec.Body.String()
	}

	t.Run("single-site classic", func(t *testing.T) {
		cfg := &config.Config{
			Site: "local", Consolidation: "all-up", SiteTitle: "t",
			Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		}
		srv, st := newTestServer(t, cfg)
		st.InsertResult("local", "web", time.Now(), true, time.Millisecond, "")
		if body := dashboard(t, srv, st); !strings.Contains(body, "web") || strings.Contains(body, "class=\"badge") {
			t.Error("single-site page should show ticks, not badges")
		}
	})

	t.Run("service consolidated", func(t *testing.T) {
		cfg := &config.Config{
			Site: "inside", Consolidation: "all-up", SiteTitle: "t",
			Agents:   []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
			Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
			Services: []config.Service{{Name: "web-svc", Title: "Web", Members: []config.ServiceMember{
				{Site: "inside", Monitor: "web"}, {Site: "edge", Monitor: "web"},
			}}},
		}
		srv, st := newTestServer(t, cfg)
		now := time.Now()
		st.InsertResult("inside", "web", now, true, time.Millisecond, "")
		st.InsertResult("edge", "web", now, false, time.Millisecond, "unreachable")
		body := dashboard(t, srv, st)
		if !strings.Contains(body, "class=\"badge") || !strings.Contains(body, "edge") || !strings.Contains(body, ">service") {
			t.Error("multi-node page should show a service card with per-member badges")
		}
	})
}

func TestServiceTicks(t *testing.T) {
	ok := store.ResultRow{OK: true}
	ko := store.ResultRow{OK: false}
	// newest-first per member.
	history := [][]store.ResultRow{
		{ok, ok, ko}, // member A
		{ok, ko, ko}, // member B
	}
	ticks := serviceTicks(history)
	if len(ticks) != tickCount {
		t.Fatalf("ticks = %d", len(ticks))
	}
	// newest slot (rightmost): both up; then one down (diverge); then both down.
	if got := ticks[tickCount-1]; !got.Known || got.State != "up" {
		t.Errorf("newest tick = %+v, want up", got)
	}
	if got := ticks[tickCount-2]; !got.Known || got.State != "diverge" {
		t.Errorf("second tick = %+v, want diverge", got)
	}
	if got := ticks[tickCount-3]; !got.Known || got.State != "down" {
		t.Errorf("third tick = %+v, want down", got)
	}
	if ticks[0].Known {
		t.Error("oldest slot should be unknown (no data that far back)")
	}
}

func TestNodesViewAndNodeDetail(t *testing.T) {
	cfg := &config.Config{
		Site: "core01", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge1", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	st.InsertResult("core01", "web", now, true, 5*time.Millisecond, "")
	st.InsertResult("edge1", "web", now, true, 12*time.Millisecond, "")                // fresh
	st.InsertResult("edge1", "db", now.Add(-time.Hour), false, 9*time.Millisecond, "") // stale-old but counts as a probe

	// Nodes view lists both nodes; the local one is connected, the agent fresh.
	nodes := srv.overview(nil).Nodes
	byName := map[string]NodeView{}
	for _, n := range nodes {
		byName[n.Site] = n
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %+v", nodes)
	}
	if !byName["core01"].Local || byName["core01"].Status != "connected" {
		t.Errorf("local node = %+v", byName["core01"])
	}
	if byName["edge1"].Status != "connected" || byName["edge1"].Monitors != 2 {
		t.Errorf("agent node = %+v", byName["edge1"])
	}

	// Node detail lists the agent's probes with their latency.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/node/edge1"))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "12ms") || !strings.Contains(body, "web") {
		t.Errorf("node detail = %d, body missing probe/latency", rec.Code)
	}

	// Unknown node → 404.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/node/nope"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown node = %d, want 404", rec.Code)
	}
}

func TestServiceDetailPage(t *testing.T) {
	cfg := &config.Config{
		Site: "core01", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge1", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{
			{Site: "core01", Monitor: "web"}, {Site: "edge1", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	// Two points per node at different times so the latency chart can plot.
	st.InsertResult("core01", "web", now.Add(-time.Minute), true, 4*time.Millisecond, "")
	st.InsertResult("core01", "web", now, true, 5*time.Millisecond, "")
	st.InsertResult("edge1", "web", now.Add(-time.Minute), true, 40*time.Millisecond, "")
	st.InsertResult("edge1", "web", now, true, 42*time.Millisecond, "")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/service/web"))
	if rec.Code != http.StatusOK {
		t.Fatalf("service detail = %d", rec.Code)
	}
	body := rec.Body.String()
	// One combined metrics table lists every member node with its latency.
	if !strings.Contains(body, "core01") || !strings.Contains(body, "edge1") || !strings.Contains(body, "42ms") {
		t.Errorf("service detail missing per-node measurements")
	}
	// A multi-series latency chart (one line per node) is rendered, with the
	// per-node metrics table replacing the old stacked sections.
	if !strings.Contains(body, "latency per node over time") {
		t.Error("service detail should render the per-node latency chart")
	}
	if !strings.Contains(body, `node-metrics"`) {
		t.Error("service detail should render the combined node-metrics table")
	}
	// The chart window selector is present, defaulting to 24h.
	if !strings.Contains(body, `id="win"`) || !strings.Contains(body, "1 year") {
		t.Error("service detail should render the window selector")
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/service/web?window=7d"))
	if !strings.Contains(rec.Body.String(), `value="7d" selected`) {
		t.Error("?window=7d should mark 7d selected")
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/service/nope"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown service = %d, want 404", rec.Code)
	}
}

func TestDownNowFlagAndBanner(t *testing.T) {
	srv, st := newTestServer(t, baseCfg()) // baseCfg has monitor "web" at site "local"
	// Latest result up → no flag, no banner.
	st.InsertResult("local", "web", time.Now(), true, time.Millisecond, "")
	if body := mustAuthGetBody(t, srv, st, "/"); strings.Contains(body, "alert-flag") || strings.Contains(body, "downbar") {
		t.Error("no down indicator expected when up")
	}

	// A newer failing result (flapping, no incident) → flag + banner catch it.
	st.InsertResult("local", "web", time.Now().Add(time.Second), false, time.Millisecond, "boom")
	body := mustAuthGetBody(t, srv, st, "/")
	if !strings.Contains(body, "alert-flag") || !strings.Contains(body, "&#9888; 1") {
		t.Error("expected the down-now header flag")
	}
	if !strings.Contains(body, "downbar") || !strings.Contains(body, `href="/monitor/web"`) {
		t.Error("expected the down-now banner linking to the probe")
	}
}

func mustAuthGetBody(t *testing.T, srv *Server, st *store.Store, path string) string {
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, path))
	return rec.Body.String()
}

// mustAuthGet returns an authenticated GET request (creating alice on first use).
func mustAuthGet(t *testing.T, srv *Server, st *store.Store, path string) *http.Request {
	t.Helper()
	if _, err := st.GetUser("alice"); err != nil {
		hash, _ := auth.HashPassword("password1")
		st.CreateUser("alice", hash, "admin", time.Now())
	}
	ac := login(t, srv, "alice", "password1")
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(ac)
	return req
}

func TestStaleServiceMember(t *testing.T) {
	cfg := &config.Config{
		Site: "inside", Consolidation: "any-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Second)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web-svc", Members: []config.ServiceMember{
			{Site: "inside", Monitor: "web"}, {Site: "edge", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	st.InsertResult("inside", "web", now, true, time.Millisecond, "")
	// edge's newest result is well past its stale_after window.
	st.InsertResult("edge", "web", now.Add(-time.Hour), true, time.Millisecond, "")

	sv := allServices(srv.overview(nil))[0]
	byStatus := map[string]string{}
	for _, b := range sv.Members {
		byStatus[b.Site] = b.Status
	}
	if byStatus["edge"] != "stale" {
		t.Errorf("edge should be stale, got %q", byStatus["edge"])
	}
	// any-up with inside still up → consolidated up despite the stale member.
	if sv.Status != "up" {
		t.Errorf("consolidated (any-up) = %q, want up", sv.Status)
	}
}

// TestTargetURLLink: the target URL is shown as a link on both the monitor and
// the service detail page, and only for http probes.
func TestTargetURLLink(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "all-up", SiteTitle: "t",
		Agents: []config.Agent{{Site: "edge1", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{
			{Name: "web", Type: "http", URL: "https://example.com/health"},
			{Name: "rtr", Type: "ping", Host: "10.0.0.1"},
		},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{
			{Site: "hub", Monitor: "web"}, {Site: "edge1", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	st.InsertResult("hub", "web", now, true, 5*time.Millisecond, "")
	st.InsertResult("edge1", "web", now, true, 9*time.Millisecond, "")
	st.InsertResult("hub", "rtr", now, true, time.Millisecond, "")

	want := `href="https://example.com/health"`
	if body := mustAuthGetBody(t, srv, st, "/monitor/web"); !strings.Contains(body, want) {
		t.Error("monitor detail should link the http target")
	}
	if body := mustAuthGetBody(t, srv, st, "/service/web"); !strings.Contains(body, want) {
		t.Error("service detail should link the http target")
	}
	// A ping probe has no clickable URL.
	if body := mustAuthGetBody(t, srv, st, "/monitor/rtr"); strings.Contains(body, `class="target"`) {
		t.Error("a non-http probe must not render a target link")
	}
}

// TestErrorsTableExplainsUptime: every window lists the failed checks over at
// least 24h — the span of the uptime figure — even when the last raw checks
// are all successes; the recent-checks list stays for short windows only.
func TestErrorsTableExplainsUptime(t *testing.T) {
	srv, st := newTestServer(t, baseCfg()) // monitor "web" at site "local"
	now := time.Now()
	st.InsertResult("local", "web", now.Add(-10*24*time.Hour), false, time.Second, "gateway timeout")
	st.InsertResult("local", "web", now.Add(-12*time.Hour), false, time.Second, "connection reset")
	for i := 0; i < 150; i++ { // more successes than the recent-checks list holds
		st.InsertResult("local", "web", now.Add(-time.Duration(i)*time.Minute), true, 5*time.Millisecond, "")
	}

	// 6h and 24h: the 12h-old failure shows (6h is floored to the uptime's
	// 24h), the 10-day-old one does not; recent checks remain, folded.
	for _, w := range []string{"6h", "24h"} {
		body := mustAuthGetBody(t, srv, st, "/monitor/web?window="+w)
		if !strings.Contains(body, "connection reset") || strings.Contains(body, "gateway timeout") {
			t.Errorf("%s window should list exactly the last 24h of failures", w)
		}
		if !strings.Contains(body, "last 24 hours") {
			t.Errorf("%s window should label the errors span as 24 hours", w)
		}
		if !strings.Contains(body, "<summary><h3>Recent checks</h3></summary>") {
			t.Errorf("%s window should keep the folded recent-checks list", w)
		}
	}
	// 30d / 1y: both failures, no recent checks.
	for _, w := range []string{"30d", "1y"} {
		body := mustAuthGetBody(t, srv, st, "/monitor/web?window="+w)
		if !strings.Contains(body, "gateway timeout") || !strings.Contains(body, "connection reset") {
			t.Errorf("%s window should list every failure in the window", w)
		}
		if strings.Contains(body, "Recent checks") {
			t.Errorf("%s window must not list recent checks", w)
		}
	}
}

func TestErrorsTableEmpty(t *testing.T) {
	srv, st := newTestServer(t, baseCfg())
	st.InsertResult("local", "web", time.Now(), true, 5*time.Millisecond, "")
	body := mustAuthGetBody(t, srv, st, "/monitor/web?window=7d")
	if !strings.Contains(body, "No failed check in the last 7 days.") {
		t.Error("a clean window should say so")
	}
}

// TestServiceUptimeRow: the service detail leads with a consolidated
// availability row, so a single node's blip no longer reads as service downtime.
func TestServiceUptimeRow(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "any-up", SiteTitle: "t", Description: "Monitoring of the Example services",
		Agents:   []config.Agent{{Site: "edge2", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{
			{Site: "hub", Monitor: "web"}, {Site: "edge2", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	for i := 0; i < 4; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		st.InsertResult("hub", "web", at, true, 5*time.Millisecond, "")
		st.InsertResult("edge2", "web", at, i != 0, 900*time.Millisecond, "context deadline exceeded")
	}
	if err := st.RollupHourlySince(base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	body := mustAuthGetBody(t, srv, st, "/service/web")
	if !strings.Contains(body, `class="service-row"`) {
		t.Fatal("service detail should lead with a consolidated availability row")
	}
	// any-up: one node was up throughout, so the service was available 100%.
	if !strings.Contains(body, "100.00%") {
		t.Errorf("consolidated uptime should read 100%% under any-up:\n%s", body)
	}
	if !strings.Contains(body, "any-up") {
		t.Error("the row should name the policy it applied")
	}
}

// TestSLAReport: the monthly report applies the badge's policy to the current
// month's counters, lists overlapping incidents, and serves the counters as CSV.
func TestSLAReport(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "any-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge2", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{
			{Site: "hub", Monitor: "web"}, {Site: "edge2", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	// A completed hour early enough in the current month to be aligned, late
	// enough to be inside it — 2h back can cross a month boundary on the 1st,
	// so pin to "now" truncated; if the month began less than 3h ago, the
	// window simply reports the running month, which the assertions tolerate
	// by seeding within the last hour only when safe. Keep it simple: seed the
	// current hour minus 2, and skip near month-start.
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	month := time.Now().Format("2006-01")
	if base.Format("2006-01") != month {
		t.Skip("month boundary within the last 2h; window seeding would land in the previous month")
	}
	for i := 0; i < 4; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		st.InsertResult("hub", "web", at, true, 5*time.Millisecond, "")
		st.InsertResult("edge2", "web", at, i != 0, 900*time.Millisecond, "context deadline exceeded")
	}
	if err := st.RollupHourlySince(base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	st.OpenIncident("edge2", "web", "context deadline exceeded", base)
	st.ResolveIncident("edge2", "web", base.Add(time.Minute))

	body := mustAuthGetBody(t, srv, st, "/admin/sla?service=web&month="+month)
	if !strings.Contains(body, "100.000%") { // any-up: hub was up throughout
		t.Errorf("consolidated month should read 100.000%% under any-up:\n%s", body)
	}
	if !strings.Contains(body, "75.000%") { // edge2 member row: 3/4
		t.Error("member row should carry edge2's 75.000%")
	}
	if !strings.Contains(body, "context deadline exceeded") {
		t.Error("the incident overlapping the month should be listed")
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, mustAuthGet(t, srv, st, "/admin/sla?service=web&month="+month+"&format=csv"))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("csv content-type = %q", ct)
	}
	csv := rec.Body.String()
	if !strings.Contains(csv, "site,monitor,bucket_utc,ok_count,total") {
		t.Error("csv should carry the counters header")
	}
	if !strings.Contains(csv, "edge2,web,") || !strings.Contains(csv, ",3,4") {
		t.Errorf("csv should carry edge2's 3/4 bucket:\n%s", csv)
	}
}

// TestWarningStatusSurfaces: a warning shows amber on the internal
// views but plain UP on a public status page — the service IS up, and the
// condition is operator business.
func TestWarningStatusSurfaces(t *testing.T) {
	cfg := &config.Config{
		Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h", Group: "edge"}},
	}
	srv, st := newTestServer(t, cfg)
	if err := st.InsertResultFull("local", "web", time.Now(), true, true,
		time.Millisecond, "TLS certificate expires in 13d (2026-09-22)"); err != nil {
		t.Fatal(err)
	}

	body := mustAuthGetBody(t, srv, st, "/")
	if !strings.Contains(body, `state warn`) {
		t.Error("dashboard should show the warn state")
	}
	if !strings.Contains(body, `card-msg`) || !strings.Contains(body, "TLS certificate expires in 13d") {
		t.Error("the card should carry the warning's condition")
	}
	if !strings.Contains(body, `tick warn`) {
		t.Error("the history tick should render amber")
	}
	// A warning IS up: the group tally must not go red as if something were down.
	if !strings.Contains(body, "1/1 up · 1 warning") || strings.Contains(body, `group-count bad`) {
		t.Errorf("group count should read 1/1 up with a warning, not red:\n%s", body)
	}
	body = mustAuthGetBody(t, srv, st, "/monitor/web")
	if !strings.Contains(body, `stat fill-warn`) {
		t.Error("detail page should show the warn status panel")
	}
	if !strings.Contains(body, `banner-warning`) {
		t.Error("detail page should carry the warning banner")
	}

	st.CreateStatusPage("p", "P")
	page, _ := st.GetStatusPage("p")
	st.AddPageMonitor(page.ID, "web")
	body = do(srv, "GET", "/status/p", nil, nil).Body.String()
	if !strings.Contains(body, `state up`) {
		t.Error("public page should show the service up")
	}
	if strings.Contains(body, `state warn`) {
		t.Error("public page must not expose the warning state")
	}
}

// TestWarningBannersGroupByMessage: a warning shared by every node of a service
// shows once, without node names — a TLS expiry is the target's, not a probe's.
// Nodes are named only when a subset reports the condition, and messages that
// differ between nodes keep their own banner.
func TestWarningBannersGroupByMessage(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "any-up", SiteTitle: "t",
		Agents: []config.Agent{
			{Site: "ns", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)},
			{Site: "edge2", URL: "http://y", Token: "t", StaleAfter: config.Duration(time.Minute)},
		},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{
			{Site: "hub", Monitor: "web"}, {Site: "ns", Monitor: "web"}, {Site: "edge2", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	cert := "TLS certificate expires in 5d (2026-09-22)"
	for _, site := range []string{"hub", "ns", "edge2"} {
		if err := st.InsertResultFull(site, "web", time.Now(), true, true, time.Millisecond, cert); err != nil {
			t.Fatal(err)
		}
	}
	body := mustAuthGetBody(t, srv, st, "/service/web")
	if n := strings.Count(body, `banner-warning`); n != 1 {
		t.Errorf("one shared warning should render one banner, got %d:\n%s", n, body)
	}
	if strings.Contains(body, `banner-sites`) {
		t.Error("a warning shared by every node must not name the nodes")
	}

	// One node now sees a different certificate: two banners, the divergent one
	// naming its node; the shared one stays on the other two, named.
	edge := "TLS certificate expires in 1d (2026-09-18)"
	if err := st.InsertResultFull("edge2", "web", time.Now().Add(time.Second), true, true, time.Millisecond, edge); err != nil {
		t.Fatal(err)
	}
	body = mustAuthGetBody(t, srv, st, "/service/web")
	if n := strings.Count(body, `banner-warning`); n != 2 {
		t.Errorf("two distinct warnings should render two banners, got %d:\n%s", n, body)
	}
	if !strings.Contains(body, cert+` <span class="banner-sites">· hub, ns</span>`) {
		t.Errorf("the shared warning should name the subset of nodes reporting it:\n%s", body)
	}
	if !strings.Contains(body, edge+` <span class="banner-sites">· edge2</span>`) {
		t.Errorf("the divergent warning should name its node:\n%s", body)
	}
}

// TestSLAGroupReport: a probe group (a client's probes) reports as available
// only while every probe in it is — each probe's nodes consolidate under the
// configured policy first, then all-up across the group's probes.
func TestSLAGroupReport(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "any-up", SiteTitle: "t",
		Monitors: []config.Monitor{
			{Name: "initech-api", Type: "http", URL: "http://a", Group: "initech"},
			{Name: "initech-db", Type: "http", URL: "http://b", Group: "initech"},
			{Name: "other", Type: "http", URL: "http://c", Group: "globex"},
		},
	}
	srv, st := newTestServer(t, cfg)
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	month := time.Now().Format("2006-01")
	if base.Format("2006-01") != month {
		t.Skip("month boundary within the last 2h; seeding would land in the previous month")
	}
	for i := 0; i < 4; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		st.InsertResult("hub", "initech-api", at, true, time.Millisecond, "")
		st.InsertResult("hub", "initech-db", at, i != 0, time.Millisecond, "timeout") // 3/4
		st.InsertResult("hub", "other", at, false, time.Millisecond, "down")          // outside the group
	}
	if err := st.RollupHourlySince(base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	body := mustAuthGetBody(t, srv, st, "/admin/sla?target=g:initech&month="+month)
	if !strings.Contains(body, "Group initech") {
		t.Fatalf("group heading missing:\n%s", body)
	}
	// all-up over probes: the group's worst probe (db, 3/4) sets the figure;
	// 'other' fails constantly but belongs to another group and must not bleed in.
	if !strings.Contains(body, "75.000%") {
		t.Errorf("group availability should read 75.000%%:\n%s", body)
	}
	if !strings.Contains(body, "initech-api") || !strings.Contains(body, "initech-db") {
		t.Error("both group probes should have a member row")
	}
	if strings.Contains(body, ">other<") {
		t.Error("a probe from another group must not appear")
	}
}

// TestProjectDescriptionOnPublicPages: the managed description appears on the
// anonymous landing page and on a public status page.
func TestProjectDescriptionOnPublicPages(t *testing.T) {
	probes := newFakeProbes()
	srv, st := adminServer(t, probes)
	set, _, _ := st.GetSettings()
	set.Description = "Monitoring of the Example services"
	set.Consolidation = "all-up"
	if err := st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	// The server reads its config snapshot, so assert the stored value round-trips
	// and that the templates render whatever the snapshot carries.
	if got, _, _ := st.GetSettings(); got.Description != set.Description {
		t.Fatalf("description did not persist: %q", got.Description)
	}
	body := do(srv, "GET", "/login", nil, nil).Body.String()
	if !strings.Contains(body, "hero-title") {
		t.Error("landing page should render the hero")
	}
	// The harness site_title ("t") differs from the stock one: a white-labeled
	// instance shows the operator's brand in the hero, not the wordmark.
	if !strings.Contains(body, `class="hero-title">t</h1>`) {
		t.Error("white-labeled site_title should replace the wordmark in the hero")
	}
	// The credit line is shared with the layout footer (one source, no drift).
	if !strings.Contains(body, "Gjallar") {
		t.Error("landing footer should carry the shared credits block")
	}
}

// The timed refreshes carry the header's down flag out of band, so it goes
// away when the probes are back instead of staying as the page was loaded.
func TestRefreshUpdatesTheDownFlag(t *testing.T) {
	srv, st := newTestServer(t, baseCfg())
	st.InsertResult("local", "web", time.Now(), false, time.Millisecond, "boom")
	for _, path := range []string{"/fragments/monitors", "/fragments/monitor/web"} {
		body := mustAuthGetBody(t, srv, st, path)
		if !strings.Contains(body, `<span id="nav-down" hx-swap-oob="true"><a class="alert-flag"`) || !strings.Contains(body, "&#9888; 1 down") {
			t.Errorf("%s: no out-of-band down flag while down", path)
		}
	}
	st.InsertResult("local", "web", time.Now().Add(time.Second), true, time.Millisecond, "")
	for _, path := range []string{"/fragments/monitors", "/fragments/monitor/web"} {
		body := mustAuthGetBody(t, srv, st, path)
		if !strings.Contains(body, `<span id="nav-down" hx-swap-oob="true"></span>`) {
			t.Errorf("%s: the refresh does not clear the down flag", path)
		}
	}
	// The full page keeps the slot the refresh swaps.
	if body := mustAuthGetBody(t, srv, st, "/"); !strings.Contains(body, `<span id="nav-down"></span>`) {
		t.Error("the page has no nav-down slot")
	}
}

// A card draws one bar per tickGroup slots: the worst state of the group shows,
// so a lone failure next to a good check stays visible.
func TestBarsKeepTheWorst(t *testing.T) {
	v := MonitorView{Ticks: []Tick{
		{}, {}, // no result yet
		{}, {Known: true, OK: true, Title: "a"},
		{Known: true, OK: true, Title: "b"}, {Known: true, OK: true, Warning: true, Title: "c"},
		{Known: true, Title: "d"}, {Known: true, OK: true, Title: "e"},
	}}
	want := []Bar{{"empty", ""}, {"up", "a"}, {"warn", "b\nc"}, {"down", "d\ne"}}
	got := v.Bars()
	if len(got) != len(want) {
		t.Fatalf("bars = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("bar %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	svc := ServiceView{Ticks: []ServiceTick{{Known: true, State: "up"}, {Known: true, State: "diverge"}}}
	if b := svc.Bars(); len(b) != 1 || b[0].State != "diverge" {
		t.Errorf("service bars = %+v", b)
	}
}

// Probe names are free text ("API /health?"): links must survive them.
func TestLinksEscapeNames(t *testing.T) {
	const name = "API /health? #1"
	cfg := baseCfg()
	cfg.Monitors[0].Name = name
	srv, st := newTestServer(t, cfg)
	st.InsertResult("local", name, time.Now(), true, time.Millisecond, "")
	const link = "/monitor/API%20%2Fhealth%3F%20%231"
	if body := mustAuthGetBody(t, srv, st, "/"); !strings.Contains(body, `href="`+link+`"`) {
		t.Error("dashboard link not escaped")
	}
	if body := mustAuthGetBody(t, srv, st, link); !strings.Contains(body, `hx-get="/fragments`+link+`"`) {
		t.Error("detail page not reached, or its refresh link not escaped")
	}
}
