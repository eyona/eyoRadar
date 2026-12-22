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

func TestAdminAlertCRUD(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	if rec := do(srv, "GET", "/admin/alerts", nil, ac); rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/alerts = %d", rec.Code)
	}

	// Save a valid freemobile alert.
	good := url.Values{"name": {"sms"}, "type": {"freemobile"}, "username": {"123"}, "password": {"key"}, "new": {"1"}}
	if rec := do(srv, "POST", "/admin/alerts/save", good, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save valid = %d", rec.Code)
	}
	if a, err := st.GetAlert("sms"); err != nil || a.Type != "freemobile" || a.Username != "123" {
		t.Fatalf("alert not saved: %+v err=%v", a, err)
	}

	// An invalid shoutrrr URL is rejected.
	bad := url.Values{"name": {"bad"}, "type": {""}, "url": {"not-a-shoutrrr-url"}, "new": {"1"}}
	rec := do(srv, "POST", "/admin/alerts/save", bad, ac)
	if rec.Code == http.StatusSeeOther {
		t.Error("invalid alert should not redirect")
	}
	if _, err := st.GetAlert("bad"); err == nil {
		t.Error("invalid alert should not persist")
	}

	// Delete the good one.
	if rec := do(srv, "POST", "/admin/alerts/delete", url.Values{"name": {"sms"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d", rec.Code)
	}
}

func TestAdminAlertTest(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	status := http.StatusOK
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer gw.Close()

	form := url.Values{
		"name": {"sig"}, "type": {"signal"}, "url": {gw.URL + "/v2/send"},
		"number": {"+336"}, "recipients": {"+337"},
	}

	// Gateway returns 200 → success reported, nothing persisted.
	rec := do(srv, "POST", "/admin/alerts/test", form, ac)
	if !strings.Contains(rec.Body.String(), "Test notification sent") {
		t.Errorf("expected success, body=%q", snippet(rec.Body.String()))
	}
	if _, err := st.GetAlert("sig"); err == nil {
		t.Error("test must not persist the alert")
	}

	// Gateway returns 400 (the ns6 situation) → the exact delivery error shows.
	status = http.StatusBadRequest
	rec = do(srv, "POST", "/admin/alerts/test", form, ac)
	body := rec.Body.String()
	if !strings.Contains(body, "Delivery failed") || !strings.Contains(body, "400") {
		t.Errorf("expected 400 delivery error, body=%q", snippet(body))
	}
}

func TestAlertDeleteGuardedByReference(t *testing.T) {
	// A server whose defaults reference an alert must refuse to delete it.
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.UpsertAlert(store.AlertRow{Name: "ops", Type: "freemobile", Username: "1", Password: "2"})
	cfg := &config.Config{Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Defaults: config.Defaults{Alerts: []string{"ops"}},
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}}}
	srv, err := New(func() *config.Config { return cfg }, st, newFakeProbes())
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	rec := do(srv, "POST", "/admin/alerts/delete", url.Values{"name": {"ops"}}, ac)
	if !strings.Contains(rec.Body.String(), "still used by the defaults") {
		t.Errorf("expected reference guard, body has error? %v", strings.Contains(rec.Body.String(), "login-error"))
	}
	if _, err := st.GetAlert("ops"); err != nil {
		t.Error("referenced alert should not have been deleted")
	}
}

func TestAdminAlertRoutes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.UpsertAlert(store.AlertRow{Name: "ops", Type: "freemobile", Username: "1", Password: "2"})
	st.UpsertAlert(store.AlertRow{Name: "slack-acme", URL: "generic://example.com"})
	cfg := &config.Config{Site: "local", Consolidation: "all-up", SiteTitle: "t",
		Alerts: map[string]config.Alert{"ops": {}, "slack-acme": {}},
		Monitors: []config.Monitor{
			{Name: "acme-web", Type: "http", URL: "http://h", Category: "Clients", Group: "Acme"},
			{Name: "acme-api", Type: "http", URL: "http://h", Category: "Clients", Group: "Acme"},
		}}
	srv, err := New(func() *config.Config { return cfg }, st, newFakeProbes())
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// Saved canonical, with its mode.
	form := url.Values{"selector": {" Clients / Acme "}, "alerts": {"slack-acme"}, "mode": {"replace"}}
	if rec := do(srv, "POST", "/admin/alerts/routes/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save route = %d: %s", rec.Code, rec.Body.String())
	}
	routes, _ := st.ListAlertRoutes()
	if len(routes) != 1 || routes[0].Selector != "clients/acme" || !routes[0].Replace || routes[0].Alerts[0] != "slack-acme" {
		t.Fatalf("route not saved canonical: %+v", routes)
	}

	// Rejected before reaching the database: unknown channel, bad selector,
	// no channel without replace.
	for _, bad := range []url.Values{
		{"selector": {"clients/globex"}, "alerts": {"slack-globex"}, "mode": {"add"}},
		{"selector": {"a/b/c"}, "alerts": {"ops"}, "mode": {"add"}},
		{"selector": {"clients/globex"}, "alerts": {""}, "mode": {"add"}},
	} {
		if rec := do(srv, "POST", "/admin/alerts/routes/save", bad, ac); rec.Code == http.StatusSeeOther ||
			!strings.Contains(rec.Body.String(), "login-error") {
			t.Errorf("route %v should be refused with an error", bad)
		}
	}
	if routes, _ := st.ListAlertRoutes(); len(routes) != 1 {
		t.Errorf("a refused route was stored: %+v", routes)
	}

	// The page lists it with the probes it covers (live config).
	cfg.AlertRoutes = []config.AlertRoute{{Match: "clients/acme", Alerts: []string{"slack-acme"}, Replace: true}}
	body := do(srv, "GET", "/admin/alerts", nil, ac).Body.String()
	if !strings.Contains(body, "clients/acme") || !strings.Contains(body, "<td>2</td>") || !strings.Contains(body, "instead of defaults") {
		t.Error("route row should show the selector, 2 covered probes and the mode")
	}
	// A channel a route uses cannot be deleted.
	rec := do(srv, "POST", "/admin/alerts/delete", url.Values{"name": {"slack-acme"}}, ac)
	if !strings.Contains(rec.Body.String(), "still used by the route clients/acme") {
		t.Error("deleting a routed channel should name the route")
	}

	if rec := do(srv, "POST", "/admin/alerts/routes/delete", url.Values{"selector": {"clients/acme"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete route = %d", rec.Code)
	}
	if routes, _ := st.ListAlertRoutes(); len(routes) != 0 {
		t.Errorf("route not deleted: %+v", routes)
	}
}

// A Slack alert is a bot token and a channel ID; once saved, the token never
// goes back to the browser, and saving the form untouched keeps it.
func TestAdminAlertSlackKeepsTokenHidden(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	const token = "xoxb-" + "123456789012-1234567890123-4mt0t4l1YL3g1T5L4cK70k3N"

	// The channel name instead of its ID is refused, with the reason.
	form := url.Values{"name": {"slack-acme"}, "type": {"slack"}, "new": {"1"},
		"slack_token": {token}, "slack_channels": {"#supervision"}}
	rec := do(srv, "POST", "/admin/alerts/save", form, ac)
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "not a channel ID") {
		t.Fatalf("channel name accepted: %d %q", rec.Code, snippet(rec.Body.String()))
	}

	form.Set("slack_channels", "C001CH4NN3L")
	if rec := do(srv, "POST", "/admin/alerts/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %q", rec.Code, snippet(rec.Body.String()))
	}
	a, err := st.GetAlert("slack-acme")
	if err != nil || a.Type != "slack" || a.Password != token || len(a.Recipients) != 1 || a.Recipients[0] != "C001CH4NN3L" {
		t.Fatalf("stored %+v err=%v", a, err)
	}

	for _, path := range []string{"/admin/alerts", "/admin/alerts/edit/slack-acme"} {
		body := do(srv, "GET", path, nil, ac).Body.String()
		if strings.Contains(body, "4mt0t4l1YL3g1T5L4cK70k3N") {
			t.Errorf("%s shows the token", path)
		}
		if !strings.Contains(body, "C001CH4NN3L") {
			t.Errorf("%s does not show the channel", path)
		}
	}

	// Saved again with the token field empty: the stored token stays.
	form.Del("new")
	form.Set("slack_token", "")
	if rec := do(srv, "POST", "/admin/alerts/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("resave = %d %q", rec.Code, snippet(rec.Body.String()))
	}
	if a, _ := st.GetAlert("slack-acme"); a.Password != token {
		t.Error("empty token field dropped the stored token")
	}
}

func TestAlertTargetMasksSecrets(t *testing.T) {
	for _, c := range []struct {
		a    store.AlertRow
		want string
	}{
		{store.AlertRow{URL: "telegram://123:SECRET@telegram?chats=42"}, "telegram://•••@telegram?•••"},
		{store.AlertRow{URL: "ntfy://ntfy.sh/topic"}, "ntfy://ntfy.sh/topic"},
		{store.AlertRow{Type: "slack", Password: "xoxb-SECRET", Recipients: []string{"C1", "C2"}}, "slack C1, C2"},
		{store.AlertRow{Type: "signal", URL: "https://api:SECRET@gw/v2/send", Number: "+336", Recipients: []string{"+337"}}, "+336 → +337"},
	} {
		if got := alertTarget(c.a); got != c.want {
			t.Errorf("alertTarget(%+v) = %q, want %q", c.a, got, c.want)
		}
	}
}

// A shoutrrr URL or a gateway holding a credential is a secret like a token:
// held back by the edit form, kept when saved empty. A plain URL is shown.
func TestAdminAlertURLSecretsHidden(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	const tgURL = "telegram://123456:S3CR3TB0TT0K3N@telegram?chats=42"
	const fallback = "https://api:G4T3W4YK3Y@gw2.example.com/v2/send"
	st.UpsertAlert(store.AlertRow{Name: "tg", URL: tgURL})
	st.UpsertAlert(store.AlertRow{Name: "sig", Type: "signal", URL: "https://gw1.example.com/v2/send",
		Number: "+33600000000", Recipients: []string{"+33611111111"}, FallbackURLs: []string{fallback}})

	body := do(srv, "GET", "/admin/alerts/edit/tg", nil, ac).Body.String()
	if strings.Contains(body, "S3CR3TB0TT0K3N") || !strings.Contains(body, "telegram://•••@telegram?•••") {
		t.Errorf("tg form: %q", snippet(body))
	}
	body = do(srv, "GET", "/admin/alerts/edit/sig", nil, ac).Body.String()
	if strings.Contains(body, "G4T3W4YK3Y") || !strings.Contains(body, "https://gw1.example.com/v2/send") {
		t.Errorf("signal form: %q", snippet(body))
	}

	// Saved with the held-back fields empty: the stored values stay.
	form := url.Values{"name": {"sig"}, "type": {"signal"}, "url": {"https://gw1.example.com/v2/send"},
		"number": {"+33600000000"}, "recipients": {"+33611111111"}, "fallback_urls": {""}}
	if rec := do(srv, "POST", "/admin/alerts/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %q", rec.Code, snippet(rec.Body.String()))
	}
	if a, _ := st.GetAlert("sig"); len(a.FallbackURLs) != 1 || a.FallbackURLs[0] != fallback {
		t.Errorf("fallbacks = %v", a.FallbackURLs)
	}
	// Ticked, the box removes them.
	form.Set("clear_fallbacks", "1")
	do(srv, "POST", "/admin/alerts/save", form, ac)
	if a, _ := st.GetAlert("sig"); len(a.FallbackURLs) != 0 {
		t.Errorf("fallbacks not removed: %v", a.FallbackURLs)
	}

	// Seeded from a file, the type reads "shoutrrr"; the form says "".
	st.UpsertAlert(store.AlertRow{Name: "tg", Type: "shoutrrr", URL: tgURL})
	form = url.Values{"name": {"tg"}, "type": {""}, "url": {""}}
	if rec := do(srv, "POST", "/admin/alerts/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save tg = %d %q", rec.Code, snippet(rec.Body.String()))
	}
	if a, _ := st.GetAlert("tg"); a.URL != tgURL {
		t.Errorf("url = %q", a.URL)
	}
}
