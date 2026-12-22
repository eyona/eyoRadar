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

func TestNormalizeScope(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"  ", ""},
		{"Clients/ACME", "clients/acme"},
		{"clients / acme ; internal\nclients/foo, clients/acme", "clients/acme, internal, clients/foo"},
		{",,clients,", "clients"},
	} {
		got, err := normalizeScope(c.in)
		if err != nil || got != c.want {
			t.Errorf("normalizeScope(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"a/b/c", "clients/", "/acme"} {
		if _, err := normalizeScope(bad); err == nil {
			t.Errorf("normalizeScope(%q): want an error", bad)
		}
	}
}

func TestScopeAllows(t *testing.T) {
	sc := scopeFor(&store.User{Role: "user", Scope: "clients/acme, internal"})
	for _, c := range []struct {
		cat, grp string
		want     bool
	}{
		{"Clients", "Acme", true},
		{"Clients", "Foo", false},
		{"Clients", "", false},
		{"", "DNS", true}, // default tab, any group
		{"Infra", "", false},
	} {
		if got := sc.allows(c.cat, c.grp); got != c.want {
			t.Errorf("allows(%q, %q) = %v, want %v", c.cat, c.grp, got, c.want)
		}
	}
	if scopeFor(&store.User{Role: "admin", Scope: "clients/acme"}) != nil {
		t.Error("an admin's scope must be ignored")
	}
	// Fail closed: a user without a scope sees nothing, never everything.
	if sc := scopeFor(&store.User{Role: "user"}); sc == nil || sc.allows("", "") || sc.allows("Clients", "Acme") {
		t.Error("an empty scope must restrict to nothing")
	}
}

// scopedServer is a hub with an internal probe, two clients each consolidated
// across two nodes, and a standalone probe of client acme.
func scopedServer(t *testing.T) (*Server, *store.Store) {
	cfg := &config.Config{
		Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Agents: []config.Agent{{Site: "edge", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Hour)}},
		Monitors: []config.Monitor{
			{Name: "core-db", Type: "ping", Host: "h", Group: "Databases"},
			{Name: "acme-web", Type: "http", URL: "http://acme", Category: "Clients", Group: "Acme"},
			{Name: "acme-api", Type: "http", URL: "http://acme/api", Category: "Clients", Group: "Acme"},
			{Name: "foo-web", Type: "http", URL: "http://foo", Category: "Clients", Group: "Foo"},
		},
		Services: []config.Service{
			{Name: "acme-svc", Members: []config.ServiceMember{{Site: "local", Monitor: "acme-web"}, {Site: "edge", Monitor: "acme-web"}}},
			{Name: "foo-svc", Members: []config.ServiceMember{{Site: "local", Monitor: "foo-web"}, {Site: "edge", Monitor: "foo-web"}}},
			// placed under acme by its first member, but lists foo's and an internal probe too
			{Name: "mixed-svc", Members: []config.ServiceMember{{Site: "local", Monitor: "acme-web"},
				{Site: "local", Monitor: "foo-web"}, {Site: "local", Monitor: "core-db"}}},
			// acme-api with the agent's own probe: hidden from acme, and acme-api
			// then shows on its own instead of vanishing with the service
			{Name: "acme-edge-svc", Members: []config.ServiceMember{{Site: "local", Monitor: "acme-api"}, {Site: "edge", Monitor: "edge-only"}}},
		},
	}
	srv, st := newTestServer(t, cfg)
	now := time.Now()
	for _, site := range []string{"local", "edge"} {
		st.InsertResult(site, "acme-web", now, true, time.Millisecond, "")
		st.InsertResult(site, "foo-web", now, false, time.Millisecond, "foo unreachable")
	}
	st.InsertResult("local", "acme-api", now, false, time.Millisecond, "acme api down")
	st.InsertResult("local", "core-db", now, false, time.Millisecond, "core down")
	st.InsertResult("edge", "edge-only", now, false, time.Millisecond, "agent's own probe")
	st.OpenIncident("local", "foo-web", "foo incident", now.Add(-time.Minute))
	st.OpenIncident("local", "acme-api", "acme incident", now.Add(-time.Minute))
	return srv, st
}

func scopedLogin(t *testing.T, srv *Server, st *store.Store, user, role, scope string) *http.Cookie {
	t.Helper()
	hash, _ := auth.HashPassword("password1")
	if err := st.CreateUser(user, hash, role, time.Now()); err != nil {
		t.Fatal(err)
	}
	if scope != "" {
		if err := st.SetUserScope(user, scope); err != nil {
			t.Fatal(err)
		}
	}
	return login(t, srv, user, "password1")
}

func TestScopedUserSeesOnlyTheirGroup(t *testing.T) {
	srv, st := scopedServer(t)
	bob := scopedLogin(t, srv, st, "bob", "user", "clients/acme")

	for _, path := range []string{"/", "/fragments/monitors"} {
		body := do(srv, "GET", path, nil, bob).Body.String()
		for _, want := range []string{"acme-svc", `class="panel-title" href="/monitor/acme-api"`, "acme incident"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q", path, want)
			}
		}
		for _, leak := range []string{"foo-svc", "mixed-svc", "acme-edge-svc", "foo-web", "core-db", "Databases", "foo incident", "edge-only"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s: leaks %q", path, leak)
			}
		}
	}
	// Header indicator: only acme-api is down within the scope.
	if body := do(srv, "GET", "/", nil, bob).Body.String(); !strings.Contains(body, "&#9888; 1 down</a>") {
		t.Errorf("down-now indicator should count 1 probe, got %q", snippet(body))
	}

	for path, want := range map[string]int{
		"/monitor/acme-api":           http.StatusOK,
		"/fragments/monitor/acme-api": http.StatusOK,
		"/service/acme-svc":           http.StatusOK,
		"/fragments/service/acme-svc": http.StatusOK,
		"/monitor/foo-web":            http.StatusNotFound,
		"/fragments/monitor/foo-web":  http.StatusNotFound,
		"/monitor/core-db":            http.StatusNotFound,
		"/service/foo-svc":            http.StatusNotFound,
		"/fragments/service/foo-svc":  http.StatusNotFound,
		"/service/mixed-svc":          http.StatusNotFound,
	} {
		if got := do(srv, "GET", path, nil, bob).Code; got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}

	for _, site := range []string{"local", "edge"} {
		body := do(srv, "GET", "/node/"+site, nil, bob).Body.String()
		if !strings.Contains(body, "acme-web") {
			t.Errorf("/node/%s: missing acme-web", site)
		}
		for _, leak := range []string{"foo-web", "core-db", "edge-only"} {
			if strings.Contains(body, leak) {
				t.Errorf("/node/%s: leaks %q", site, leak)
			}
		}
	}
}

// A user without a scope sees nothing and changes nothing: an account created
// without one must not see every client.
func TestUnscopedUserSeesNothing(t *testing.T) {
	srv, st := scopedServer(t)
	carol := scopedLogin(t, srv, st, "carol", "user", "")
	body := do(srv, "GET", "/", nil, carol).Body.String()
	for _, leak := range []string{"acme-svc", "foo-svc", "core-db", "foo incident", "acme-web"} {
		if strings.Contains(body, leak) {
			t.Errorf("dashboard leaks %q", leak)
		}
	}
	if got := do(srv, "GET", "/monitor/foo-web", nil, carol).Code; got != http.StatusNotFound {
		t.Errorf("/monitor/foo-web = %d, want 404", got)
	}
	var a announced
	a.wire(srv, st)
	form := url.Values{"monitor": {"acme-web"}, "hours": {"1"}, "reason": {"x"}}
	if got := do(srv, "POST", "/maintenance/start", form, carol).Code; got != http.StatusNotFound {
		t.Errorf("maintenance by an unscoped user = %d, want 404", got)
	}
	if body := do(srv, "GET", "/", nil, carol).Body.String(); !strings.Contains(body, "no probe to show") {
		t.Error("the empty dashboard should say why")
	}
}

func TestAdminSeesEverything(t *testing.T) {
	srv, st := scopedServer(t)
	for _, c := range []*http.Cookie{
		scopedLogin(t, srv, st, "alice", "admin", "clients/acme"), // ignored for an admin
	} {
		body := do(srv, "GET", "/", nil, c).Body.String()
		for _, want := range []string{"acme-svc", "foo-svc", "core-db", "foo incident"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q", want)
			}
		}
		if got := do(srv, "GET", "/monitor/foo-web", nil, c).Code; got != http.StatusOK {
			t.Errorf("/monitor/foo-web = %d", got)
		}
	}
}

func TestAdminSetsUserScope(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	ac := scopedLogin(t, srv, st, "alice", "admin", "")

	do(srv, "POST", "/admin/users/create", url.Values{
		"username": {"bob"}, "password": {"password2"}, "role": {"user"}, "scope": {"Clients/Acme"}}, ac)
	if u, _ := st.GetUser("bob"); u.Scope != "clients/acme" {
		t.Fatalf("scope at creation = %q", u.Scope)
	}

	do(srv, "POST", "/admin/users/scope", url.Values{"username": {"bob"}, "scope": {"clients/acme; Clients/Foo"}}, ac)
	if u, _ := st.GetUser("bob"); u.Scope != "clients/acme, clients/foo" {
		t.Fatalf("scope after update = %q", u.Scope)
	}

	rec := do(srv, "POST", "/admin/users/scope", url.Values{"username": {"bob"}, "scope": {"a/b/c"}}, ac)
	if !strings.Contains(rec.Body.String(), "Invalid scope") {
		t.Errorf("expected invalid-scope error, body snippet=%q", snippet(rec.Body.String()))
	}
	if u, _ := st.GetUser("bob"); u.Scope != "clients/acme, clients/foo" {
		t.Errorf("an invalid scope must not be stored, got %q", u.Scope)
	}

	do(srv, "POST", "/admin/users/scope", url.Values{"username": {"bob"}, "scope": {""}}, ac)
	if u, _ := st.GetUser("bob"); u.Scope != "" {
		t.Errorf("clearing the scope left %q", u.Scope)
	}
}
