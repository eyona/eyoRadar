package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
)

func baseCfg() *config.Config {
	return &config.Config{
		Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
	}
}

func TestHomeRedirectsToLoginWithoutPages(t *testing.T) {
	srv, _ := newTestServer(t, baseCfg())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous home without pages should redirect to /login, got %d %q",
			rec.Code, rec.Header().Get("Location"))
	}
}

func TestHomeShowsDefaultStatusPageWhenAnonymous(t *testing.T) {
	srv, st := newTestServer(t, baseCfg())
	st.CreateStatusPage("public", "Public Status")
	st.CreateStatusPage("secondary", "Secondary")
	st.SetDefaultPage("public")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil)) // no cookie
	if rec.Code != http.StatusOK {
		t.Fatalf("anonymous home with a default page = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Public Status") {
		t.Error("home should render the default status page")
	}
	// Nav offers the other status page.
	if !strings.Contains(body, "/status/secondary") {
		t.Error("home should link to the other status pages")
	}
}

func TestDashboardRequiresLoginWithUsers(t *testing.T) {
	srv, st := newTestServer(t, baseCfg())
	hash, _ := auth.HashPassword("password1")
	if err := st.CreateUser("alice", hash, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}

	// No cookie → redirect to /login.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected redirect to /login, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func login(t *testing.T, srv *Server, user, pw string) *http.Cookie {
	t.Helper()
	form := url.Values{"username": {user}, "password": {pw}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c
		}
	}
	t.Fatal("no session cookie set")
	return nil
}

func TestLoginFlow(t *testing.T) {
	srv, st := newTestServer(t, baseCfg())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())

	// Wrong password → 401.
	form := url.Values{"username": {"alice"}, "password": {"nope"}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d", rec.Code)
	}

	// Correct password → cookie, and the dashboard then loads.
	cookie := login(t, srv, "alice", "password1")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated dashboard = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Sign out") {
		t.Error("expected sign-out control in nav for a logged-in user")
	}

	// Logout clears the session.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/logout", nil)
	req.AddCookie(cookie)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("logout = %d", rec.Code)
	}
	// The old cookie is now invalid → dashboard redirects again.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("post-logout dashboard = %d, want redirect", rec.Code)
	}
}
