package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
)

func TestStatusPagePublicAndAdminFlow(t *testing.T) {
	probes := newFakeProbes()
	probes.Apply("name: api\ntype: http\nurl: http://x\n", "")
	probes.Apply("name: db\ntype: http\nurl: http://y\n", "")
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// Bad slug rejected.
	rec := do(srv, "POST", "/admin/pages/create", url.Values{"slug": {"Bad Slug"}, "title": {"x"}}, ac)
	if !strings.Contains(rec.Body.String(), "lowercase") {
		t.Errorf("expected slug validation error")
	}

	// Create a page (redirects to its editor).
	rec = do(srv, "POST", "/admin/pages/create", url.Values{"slug": {"public"}, "title": {"Public Status"}}, ac)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create page = %d", rec.Code)
	}

	// Add a monitor to it.
	rec = do(srv, "POST", "/admin/pages/monitors/add", url.Values{"slug": {"public"}, "monitor": {"api"}}, ac)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("add monitor = %d", rec.Code)
	}

	// A failed check's error stays off the public page: it may name an
	// internal address or carry the URL's query.
	st.InsertResult("local", "api", time.Now(), false, 0, `Get "http://10.2.70.5:8080/x?token=S3CR3T": dial tcp: refused`)

	// The public page (no auth) shows the added monitor but not the other one.
	rec = do(srv, "GET", "/status/public", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("public page = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Public Status") || !strings.Contains(body, "api") {
		t.Errorf("public page missing title/monitor")
	}
	if strings.Contains(body, "10.2.70.5") || strings.Contains(body, "S3CR3T") {
		t.Errorf("public page shows a check error")
	}
	if strings.Contains(body, ">db<") {
		t.Errorf("public page should not include monitor db")
	}

	// A missing page is 404.
	if rec := do(srv, "GET", "/status/nope", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("missing page = %d, want 404", rec.Code)
	}

	// Remove the monitor, then delete the page.
	do(srv, "POST", "/admin/pages/monitors/remove", url.Values{"slug": {"public"}, "monitor": {"api"}}, ac)
	do(srv, "POST", "/admin/pages/delete", url.Values{"slug": {"public"}}, ac)
	if rec := do(srv, "GET", "/status/public", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted page = %d, want 404", rec.Code)
	}
}

// A service on a public status page shows only its consolidated bar: the member
// probes and the nodes they run on stay private.
func TestStatusPageServiceShowsOnlyConsolidatedBar(t *testing.T) {
	cfg := &config.Config{
		Site: "core01", Consolidation: "all-up", SiteTitle: "t",
		Agents:   []config.Agent{{Site: "edge1", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Minute)}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web Cluster", Members: []config.ServiceMember{
			{Site: "core01", Monitor: "web"}, {Site: "edge1", Monitor: "web"},
		}}},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	// One member up, one down → that slot must render as a split (diverge) tick.
	st.InsertResult("core01", "web", now, true, 5*time.Millisecond, "")
	st.InsertResult("edge1", "web", now, false, 42*time.Millisecond, "boom")

	if err := st.CreateStatusPage("public", "Public Status"); err != nil {
		t.Fatal(err)
	}
	page, err := st.GetStatusPage("public")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddPageService(page.ID, "web"); err != nil {
		t.Fatal(err)
	}

	rec := do(srv, "GET", "/status/public", nil, nil) // anonymous
	if rec.Code != http.StatusOK {
		t.Fatalf("public page = %d", rec.Code)
	}
	body := rec.Body.String()

	if !strings.Contains(body, "Web Cluster") {
		t.Error("service title should be shown")
	}
	if !strings.Contains(body, `class="tick diverge"`) {
		t.Error("expected a split green/red tick for a partially-down service")
	}
	// No member listing: neither the node names nor the per-member badges.
	if strings.Contains(body, "badge") {
		t.Error("member badges must not appear on a public status page")
	}
	for _, leak := range []string{"edge1", "core01"} {
		if strings.Contains(body, leak) {
			t.Errorf("public page leaks member node %q", leak)
		}
	}
}

func TestStatusPagePublicWhenAuthActive(t *testing.T) {
	// Even with auth active, /status/{slug} needs no login.
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	st.CreateStatusPage("open", "Open")

	rec := do(srv, "GET", "/status/open", nil, nil) // no cookie
	if rec.Code != http.StatusOK {
		t.Fatalf("public status page requires auth: %d", rec.Code)
	}
}
