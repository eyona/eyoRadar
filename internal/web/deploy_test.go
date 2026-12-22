package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// TestAssignedAPI is the security-critical path: an agent authenticates with its
// token and gets only its site's *deployable* probes, with no credentials.
func TestAssignedAPI(t *testing.T) {
	srv, st := newTestServer(t, &config.Config{Site: "hub"})
	st.UpsertAgent(store.AgentRow{Site: "ext", URL: "http://x", Token: "s3cret"})
	st.UpsertMonitor("pub-web", "http", "Public", "name: pub-web\ntype: http\nurl: http://pub\n")
	st.UpsertMonitor("secret-db", "postgres", "", "name: secret-db\ntype: postgres\ndsn: postgres://u:p@h/db\nquery: SELECT 1\nrule: \"== 1\"\n")
	st.UpsertMonitor("mail", "imap", "", "name: mail\ntype: imap\nhost: imap.example.com\npassword: TOPSECRET\n")
	for _, m := range []string{"pub-web", "secret-db", "mail"} {
		st.SetProbeDeployments(m, []string{"ext"})
	}

	get := func(token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/assigned", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	if rec := get("wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token = %d, want 401", rec.Code)
	}
	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", rec.Code)
	}

	rec := get("s3cret")
	if rec.Code != http.StatusOK {
		t.Fatalf("assigned = %d", rec.Code)
	}
	var set api.ProbeSet
	if err := json.NewDecoder(rec.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	if set.Site != "ext" {
		t.Errorf("site = %q", set.Site)
	}
	got := map[string]string{}
	for _, p := range set.Probes {
		got[p.Name] = p.YAML
	}
	if _, ok := got["secret-db"]; ok {
		t.Error("postgres (non-deployable) must never be pushed to an agent")
	}
	if _, ok := got["pub-web"]; !ok {
		t.Error("http probe should be assigned")
	}
	mail, ok := got["mail"]
	if !ok {
		t.Fatal("imap probe should be assigned")
	}
	if strings.Contains(mail, "TOPSECRET") || strings.Contains(mail, "password") {
		t.Errorf("mailbox password must be stripped before it leaves the trust boundary:\n%s", mail)
	}
}

// TestProbeDeploySave checks the editor's deploy checkboxes persist assignments,
// and that switching a probe to a non-deployable type clears them.
func TestProbeDeploySave(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	do(srv, "POST", "/admin/probes/apply", url.Values{
		"new": {"1"}, "yaml": {"name: pub\ntype: http\nurl: http://x\n"},
		"deploy_site": {"ext", "edge2"},
	}, ac)
	if sites, _ := st.ProbeDeploymentSites("pub"); len(sites) != 2 {
		t.Errorf("deployments = %v, want [ext edge2]", sites)
	}

	// Switch to a non-deployable type: deployments must be cleared.
	do(srv, "POST", "/admin/probes/apply", url.Values{
		"yaml":        {"name: pub\ntype: postgres\ndsn: postgres://u:p@h/db\nquery: SELECT 1\nrule: \"== 1\"\n"},
		"deploy_site": {"ext"},
	}, ac)
	if sites, _ := st.ProbeDeploymentSites("pub"); len(sites) != 0 {
		t.Errorf("non-deployable type must clear deployments: %v", sites)
	}
}
