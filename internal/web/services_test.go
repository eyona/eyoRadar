package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
)

func TestAdminServiceCRUD(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	// A probe with results so it becomes an attachable target.
	st.InsertResult("edge", "api", time.Now(), true, time.Millisecond, "")

	// Bad name rejected.
	if rec := do(srv, "POST", "/admin/services/create", url.Values{"name": {"Bad Name"}}, ac); !strings.Contains(rec.Body.String(), "lowercase") {
		t.Error("bad service name not rejected")
	}

	// Create → redirect to editor.
	if rec := do(srv, "POST", "/admin/services/create", url.Values{"name": {"payments"}, "title": {"Payments"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("create = %d", rec.Code)
	}

	// The editor offers the observed target.
	if body := do(srv, "GET", "/admin/services/edit/payments", nil, ac).Body.String(); !strings.Contains(body, "edge · api") {
		t.Error("editor should list the observed (edge, api) target")
	}

	// Add the member.
	sv, _ := st.GetService("payments")
	if rec := do(srv, "POST", "/admin/services/members/add", url.Values{"name": {"payments"}, "target": {"edge|api"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("add member = %d", rec.Code)
	}
	if members, _ := st.ServiceMembers(sv.ID); len(members) != 1 || members[0].Site != "edge" || members[0].Monitor != "api" {
		t.Fatalf("member not added: %+v", members)
	}

	// Remove it, then delete the service.
	do(srv, "POST", "/admin/services/members/remove", url.Values{"name": {"payments"}, "target": {"edge|api"}}, ac)
	if members, _ := st.ServiceMembers(sv.ID); len(members) != 0 {
		t.Errorf("member not removed")
	}
	if rec := do(srv, "POST", "/admin/services/delete", url.Values{"name": {"payments"}}, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d", rec.Code)
	}
}
