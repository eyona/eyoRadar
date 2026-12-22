package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
)

func TestAdminAgentCRUD(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes()) // node site is "local"
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	if rec := do(srv, "GET", "/admin/agents", nil, ac); rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/agents = %d", rec.Code)
	}

	// Valid agent persists.
	good := url.Values{"site": {"edge"}, "url": {"https://ext"}, "token": {"tok"}, "poll_interval": {"30s"}, "new": {"1"}}
	if rec := do(srv, "POST", "/admin/agents/save", good, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save valid = %d", rec.Code)
	}
	if a, err := st.GetAgent("edge"); err != nil || a.URL != "https://ext" {
		t.Fatalf("agent not saved: %+v err=%v", a, err)
	}

	// The edit form never shows the token; saved empty, the token stays.
	good.Set("token", "S3CR3TAG3NTT0K3N")
	do(srv, "POST", "/admin/agents/save", good, ac)
	if body := do(srv, "GET", "/admin/agents/edit/edge", nil, ac).Body.String(); strings.Contains(body, "S3CR3TAG3NTT0K3N") {
		t.Error("the edit form shows the agent token")
	}
	edit := url.Values{"site": {"edge"}, "from": {"edge"}, "url": {"https://ext2"}, "token": {""}}
	if rec := do(srv, "POST", "/admin/agents/save", edit, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save with empty token = %d %q", rec.Code, snippet(rec.Body.String()))
	}
	if a, _ := st.GetAgent("edge"); a.Token != "S3CR3TAG3NTT0K3N" || a.URL != "https://ext2" {
		t.Errorf("after edit: %+v", a)
	}

	// An agent whose site equals this node's own site is rejected.
	self := url.Values{"site": {"local"}, "url": {"https://x"}, "token": {"t"}, "new": {"1"}}
	rec := do(srv, "POST", "/admin/agents/save", self, ac)
	if !strings.Contains(rec.Body.String(), "must differ from this node") {
		t.Errorf("self-site agent not rejected")
	}

	// Missing token is rejected.
	noTok := url.Values{"site": {"ext2"}, "url": {"https://x"}, "new": {"1"}}
	rec = do(srv, "POST", "/admin/agents/save", noTok, ac)
	if !strings.Contains(rec.Body.String(), "site, url and token are required") {
		t.Errorf("missing token not rejected")
	}

	// Delete.
	if rec := do(srv, "POST", "/admin/agents/delete", url.Values{"site": {"edge"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d", rec.Code)
	}
}
