package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"eyoradar/internal/auth"
)

// An admin browsing another site must not have that site drive their session:
// a cross-origin POST is refused, a same-origin one goes through.
func TestCrossSitePostIsRefused(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	cookie := login(t, srv, "alice", "password1")
	post := func(user, site string) int {
		form := url.Values{"username": {user}, "password": {"password9"}, "role": {"admin"}}
		req := httptest.NewRequest("POST", "/admin/users/create", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", site)
		if site == "cross-site" {
			req.Header.Set("Origin", "https://evil.example")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("mallory", "cross-site"); code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d, want 403", code)
	}
	if _, err := st.GetUser("mallory"); err == nil {
		t.Fatal("a cross-site POST created a user")
	}
	if code := post("carol", "same-origin"); code != http.StatusSeeOther {
		t.Fatalf("same-origin POST = %d, want 303", code)
	}
	rec := do(srv, "GET", "/login", nil, nil)
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("pages may be framed")
	}
	// Public status pages too: other sites read our status through the API.
	st.CreateStatusPage("public", "Public")
	if rec := do(srv, "GET", "/status/public", nil, nil); rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("a public status page may be framed")
	}
}

// /static serves the assets only: not the templates beside them in the
// embedded FS, and no listing.
func TestStaticServesOnlyAssets(t *testing.T) {
	srv, _ := adminServer(t, newFakeProbes())
	if rec := do(srv, "GET", "/static/charts.js", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("charts.js = %d", rec.Code)
	}
	for _, p := range []string{"/static/%2e%2e/templates/layout.tmpl", "/static/..%2ftemplates/layout.tmpl", "/static/"} {
		rec := do(srv, "GET", p, nil, nil)
		body, _ := io.ReadAll(rec.Body)
		if rec.Code == http.StatusOK || strings.Contains(string(body), "{{") {
			t.Errorf("%s = %d, %d bytes", p, rec.Code, len(body))
		}
	}
}

// A form's "back" stays on this site: browsers strip tabs and newlines from a
// Location, so "/\t/evil.example" would otherwise go to //evil.example.
func TestBackToStaysOnSite(t *testing.T) {
	for back, want := range map[string]string{
		"/monitor/web?window=7d": "/monitor/web?window=7d",
		"/\t/evil.example":       "/",
		"/\n/evil.example":       "/",
		"//evil.example":         "/",
		"/\\evil.example":        "/",
		"https://evil.example/":  "/",
		"":                       "/",
	} {
		req := httptest.NewRequest("POST", "/perf/threshold", strings.NewReader(url.Values{"back": {back}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := backTo(req); got != want {
			t.Errorf("backTo(%q) = %q, want %q", back, got, want)
		}
	}
}

// Guessing a password is cut short per account: after loginMaxFails failures
// even the right password is refused until the window passes, and another
// account is not affected.
func TestLoginThrottlesGuessing(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	for _, u := range []string{"alice", "bob"} {
		hash, _ := auth.HashPassword("password1")
		st.CreateUser(u, hash, "admin", time.Now())
	}
	try := func(user, pass string) int {
		return do(srv, "POST", "/login", url.Values{"username": {user}, "password": {pass}}, nil).Code
	}
	for i := 0; i < loginMaxFails; i++ {
		if code := try("alice", "guess"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, code)
		}
	}
	if code := try("Alice", "password1"); code != http.StatusTooManyRequests {
		t.Errorf("after %d failures, the right password = %d, want 429", loginMaxFails, code)
	}
	if code := try("bob", "password1"); code != http.StatusSeeOther {
		t.Errorf("another account = %d, want 303", code)
	}
	l := newLoginLimiter()
	now := time.Now()
	for i := 0; i < loginMaxFails; i++ {
		l.failed("carol", now)
	}
	if wait, _ := l.blocked("carol", now.Add(loginWindow+time.Second)); wait != 0 {
		t.Error("still blocked after the window")
	}
}

// A burst of parallel guesses must not all get through before the first
// failures are counted: at most the cap, plus the attempts already hashing.
func TestLoginThrottleHoldsUnderABurst(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("admin", hash, "admin", time.Now())
	codes := make(chan int, 60)
	var wg sync.WaitGroup
	for i := 0; i < cap(codes); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- do(srv, "POST", "/login", url.Values{"username": {"admin"}, "password": {"guess"}}, nil).Code
		}()
	}
	wg.Wait()
	close(codes)
	tried := 0
	for c := range codes {
		if c == http.StatusUnauthorized {
			tried++
		}
	}
	if tried > loginMaxFails+loginHashers {
		t.Errorf("%d guesses verified in a burst, want at most %d", tried, loginMaxFails+loginHashers)
	}
}
