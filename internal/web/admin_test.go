package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// fakeProbes is an in-memory ProbeAdmin for exercising the admin probe UI.
type fakeProbes struct{ yaml map[string]string }

func newFakeProbes() *fakeProbes { return &fakeProbes{yaml: map[string]string{}} }

func (f *fakeProbes) List() []config.Monitor {
	var out []config.Monitor
	for _, y := range f.yaml {
		if m, err := config.ParseMonitor([]byte(y)); err == nil {
			out = append(out, m)
		}
	}
	return out
}
func (f *fakeProbes) Raw(name string) (string, bool, bool) {
	y, ok := f.yaml[name]
	return y, true, ok
}
func (f *fakeProbes) Apply(y, renameFrom string) error {
	m, err := config.ParseMonitor([]byte(y))
	if err != nil {
		return err
	}
	tmp := &config.Config{}
	if err := tmp.SetMonitors([]config.Monitor{m}); err != nil {
		return err
	}
	if renameFrom != "" && renameFrom != m.Name {
		delete(f.yaml, renameFrom) // rename: the old entry does not survive
	}
	f.yaml[m.Name] = y
	return nil
}
func (f *fakeProbes) SetEnabled(string, bool) error { return nil }
func (f *fakeProbes) Delete(name string) error      { delete(f.yaml, name); return nil }
func (f *fakeProbes) Reload() error                 { return nil }

func adminServer(t *testing.T, probes ProbeAdmin) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}}}
	// The effective config's monitor set reflects the fake probe store, so the
	// dashboard/status pages see probes added through the admin UI.
	conf := func() *config.Config {
		c := *cfg
		if probes != nil {
			c.Monitors = probes.List()
		}
		return &c
	}
	srv, err := New(conf, st, probes)
	if err != nil {
		t.Fatal(err)
	}
	return srv, st
}

func do(srv *Server, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAdminRequiresAdminRole(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("bob", hash, "user", time.Now()) // plain user

	cookie := login(t, srv, "bob", "password1")
	if rec := do(srv, "GET", "/admin", nil, cookie); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user on /admin = %d, want 403", rec.Code)
	}

	hash2, _ := auth.HashPassword("password2")
	st.CreateUser("alice", hash2, "admin", time.Now())
	ac := login(t, srv, "alice", "password2")
	if rec := do(srv, "GET", "/admin", nil, ac); rec.Code != http.StatusOK {
		t.Fatalf("admin on /admin = %d, want 200", rec.Code)
	}
}

func TestAdminUserCreateAndLastAdminGuard(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// A plain user needs a scope: without one it would see nothing.
	do(srv, "POST", "/admin/users/create", url.Values{
		"username": {"bob"}, "password": {"password2"}, "role": {"user"}}, ac)
	if _, err := st.GetUser("bob"); err == nil {
		t.Fatal("a user was created without a scope")
	}
	do(srv, "POST", "/admin/users/create", url.Values{
		"username": {"bob"}, "password": {"password2"}, "role": {"user"}, "scope": {"clients/acme"}}, ac)
	if u, err := st.GetUser("bob"); err != nil || u.Scope != "clients/acme" {
		t.Fatalf("bob not created: %+v, %v", u, err)
	}

	// Deleting your own account is refused.
	rec := do(srv, "POST", "/admin/users/delete", url.Values{"username": {"alice"}}, ac)
	if !strings.Contains(rec.Body.String(), "your own account") {
		t.Errorf("expected self-delete guard, body snippet=%q", snippet(rec.Body.String()))
	}
	// Demoting the last admin (alice) is refused, avoiding lockout.
	rec = do(srv, "POST", "/admin/users/role", url.Values{"username": {"alice"}, "role": {"user"}}, ac)
	if !strings.Contains(rec.Body.String(), "last admin") {
		t.Errorf("expected last-admin guard, body snippet=%q", snippet(rec.Body.String()))
	}
	if u, _ := st.GetUser("alice"); !u.IsAdmin() {
		t.Error("alice should still be admin")
	}
}

func snippet(s string) string {
	if i := strings.Index(s, "login-error"); i >= 0 {
		end := i + 80
		if end > len(s) {
			end = len(s)
		}
		return s[i:end]
	}
	return "(no error shown)"
}

func TestProbeFormTypeMenu(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	body := do(srv, "GET", "/admin/probes/new", nil, ac).Body.String()
	if !strings.Contains(body, `class="type-menu"`) {
		t.Fatal("type menu missing")
	}
	for _, typ := range []string{"http", "dns", "carp", "bgp", "smtp"} {
		if !strings.Contains(body, `data-yaml=`) || !strings.Contains(body, ">"+typ+"<") {
			t.Errorf("type button %q missing", typ)
		}
	}
	// A template's content (with entity-escaped quotes) is embedded for the JS.
	if !strings.Contains(body, "record_type: A") {
		t.Error("dns template body not embedded in a button")
	}
	// The reference doc panel is present with a per-type block.
	if !strings.Contains(body, `class="probe-doc"`) || !strings.Contains(body, `class="type-doc" data-type="carp"`) {
		t.Error("probe doc panel / per-type doc missing")
	}
}

func TestAdminProbeApplyAndDelete(t *testing.T) {
	probes := newFakeProbes()
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// Valid probe applies.
	good := "name: api\ntype: http\nurl: http://x\n"
	if rec := do(srv, "POST", "/admin/probes/apply", url.Values{"yaml": {good}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply valid = %d", rec.Code)
	}
	if _, ok := probes.yaml["api"]; !ok {
		t.Fatal("probe not stored")
	}

	// Invalid YAML re-renders with an error (200, not a redirect).
	rec := do(srv, "POST", "/admin/probes/apply", url.Values{"yaml": {"name: bad\ntype: http\n"}}, ac)
	if rec.Code == http.StatusSeeOther {
		t.Error("invalid probe should not redirect")
	}
	if !strings.Contains(rec.Body.String(), "url is required") {
		t.Errorf("expected validation error, got %q", rec.Body.String())
	}

	// Delete.
	do(srv, "POST", "/admin/probes/delete", url.Values{"name": {"api"}}, ac)
	if _, ok := probes.yaml["api"]; ok {
		t.Error("probe not deleted")
	}
}

func TestAdminProbeDuplicate(t *testing.T) {
	probes := newFakeProbes()
	// Comment and field order must survive the copy untouched.
	probes.Apply("name: web\ntype: http\nurl: http://x\ngroup: Web\n", "")
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	body := do(srv, "GET", "/admin/probes/duplicate/web", nil, ac).Body.String()
	if !strings.Contains(body, "name: web-copy") {
		t.Errorf("duplicate should be renamed to web-copy:\n%s", body)
	}
	if !strings.Contains(body, "url: http://x") || !strings.Contains(body, "group: Web") {
		t.Error("duplicate should carry the original's fields")
	}
	if !strings.Contains(body, `name="new" value="1"`) {
		t.Error("duplicate must open as a new probe, not overwrite the original")
	}
	// Nothing persisted until the form is saved.
	if _, _, ok := probes.Raw("web-copy"); ok {
		t.Error("duplicate must not persist before Save")
	}

	// With web-copy taken, the next copy gets a distinct name.
	probes.Apply("name: web-copy\ntype: http\nurl: http://x\n", "")
	body = do(srv, "GET", "/admin/probes/duplicate/web", nil, ac).Body.String()
	if !strings.Contains(body, "name: web-copy-2") {
		t.Errorf("expected web-copy-2 when web-copy exists:\n%s", body)
	}

	if rec := do(srv, "GET", "/admin/probes/duplicate/nope", nil, ac); rec.Code != http.StatusNotFound {
		t.Errorf("duplicating an unknown probe = %d, want 404", rec.Code)
	}
}

func TestRenameProbeKeepsDocument(t *testing.T) {
	in := "# my probe\nname: web\ntype: http\nheaders:\n  name: not-the-probe-name\n"
	got := renameProbe(in, "web-copy")
	if !strings.Contains(got, "name: web-copy") || !strings.Contains(got, "# my probe") {
		t.Errorf("rename lost content: %q", got)
	}
	if !strings.Contains(got, "  name: not-the-probe-name") {
		t.Errorf("rename touched an indented key: %q", got)
	}
}

// TestAdminProbeRename: editing a probe and changing its name renames it (the
// edit form carries the original), instead of leaving a duplicate behind.
func TestAdminProbeRename(t *testing.T) {
	probes := newFakeProbes()
	probes.Apply("name: old\ntype: http\nurl: http://x\n", "")
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// The edit form carries the probe being edited, so a name change is a rename.
	body := do(srv, "GET", "/admin/probes/edit/old", nil, ac).Body.String()
	if !strings.Contains(body, `name="original" value="old"`) {
		t.Error("edit form should carry the original probe name")
	}

	rec := do(srv, "POST", "/admin/probes/apply", url.Values{
		"yaml": {"name: renamed\ntype: http\nurl: http://x\n"}, "original": {"old"},
	}, ac)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("rename = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := probes.yaml["renamed"]; !ok {
		t.Error("probe missing under the new name")
	}
	if _, ok := probes.yaml["old"]; ok {
		t.Error("old probe survived the rename (duplicate)")
	}
}

// TestAdminProbesListShowsCategory: the probe list carries each probe's
// category (the client tab) next to its group, as sortable data attributes —
// disabled probes included, read from their stored definition.
func TestAdminProbesListShowsCategory(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	st.UpsertMonitor("www", "http", "Globex", "name: www\ntype: http\nurl: http://h\ncategory: Clients\ngroup: Globex\n")
	st.UpsertMonitor("mx", "ping", "Mail", "name: mx\ntype: ping\nhost: h\ngroup: Mail\n")
	st.SetMonitorEnabled("www", false)

	body := do(srv, "GET", "/admin/probes", nil, ac).Body.String()
	for _, want := range []string{
		`data-name="www" data-type="http" data-category="Clients" data-group="Globex" data-state="disabled"`,
		`data-name="mx" data-type="ping" data-category="Internal" data-group="Mail" data-state="enabled"`,
		`class="th-sort" data-key="category"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("probe list missing %s", want)
		}
	}
}

// TestFooterVersionForUsersOnly: logged-in pages show the running release in
// the footer; public pages don't tell which build they run.
func TestFooterVersionForUsersOnly(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	srv.SetVersion("2026.10.0")
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	if body := do(srv, "GET", "/", nil, ac).Body.String(); !strings.Contains(body, `<span class="version" title="running release">2026.10.0</span>`) {
		t.Error("a logged-in page should show the version in the footer")
	}
	if body := do(srv, "GET", "/login", nil, nil).Body.String(); strings.Contains(body, "2026.10.0") {
		t.Error("the login page must not reveal the version")
	}
}
