package web

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type announced struct {
	mu    sync.Mutex
	msgs  []string
	syncs int
}

func (a *announced) wire(srv *Server, st *store.Store) {
	srv.SetMaintenance(func(monitor, title, message string, _ ...alert.Fact) {
		a.mu.Lock()
		a.msgs = append(a.msgs, title+" | "+message)
		a.mu.Unlock()
	}, func() {
		a.mu.Lock()
		a.syncs++
		a.mu.Unlock()
	}, func(monitor string, t time.Time) bool {
		_, ok, _ := st.ActiveMaintenance(monitor, t)
		return ok
	})
}

// A client (not an admin) opens a window on its own probe, changes it and
// ends it; it cannot touch another client's probe.
func TestClientMaintenanceWindow(t *testing.T) {
	srv, st, _, client := perfServer(t)
	var a announced
	a.wire(srv, st)

	body := do(srv, "GET", "/monitor/acme-web", nil, client).Body.String()
	if !strings.Contains(body, "Open a maintenance window") {
		t.Fatal("the detail page should offer a maintenance window")
	}

	// A reason is required, and only the offered lengths.
	for _, form := range []url.Values{
		{"monitor": {"acme-web"}, "hours": {"2"}, "reason": {"   "}},
		{"monitor": {"acme-web"}, "hours": {"12"}, "reason": {"upgrade"}},
		{"monitor": {"acme-web"}, "hours": {"2"}, "reason": {strings.Repeat("x", 201)}},
	} {
		if rec := do(srv, "POST", "/maintenance/start", form, client); rec.Code != http.StatusBadRequest {
			t.Errorf("start %v = %d, want 400", form, rec.Code)
		}
	}

	form := url.Values{"monitor": {"acme-web"}, "hours": {"2"}, "reason": {"server  upgrade"}, "back": {"/monitor/acme-web"}}
	rec := do(srv, "POST", "/maintenance/start", form, client)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/monitor/acme-web" {
		t.Fatalf("start = %d → %q", rec.Code, rec.Header().Get("Location"))
	}
	w, ok, _ := st.ActiveMaintenance("acme-web", time.Now())
	if !ok || w.CreatedBy != "acme" || w.Reason != "server upgrade" || w.End.Sub(w.Start) != 2*time.Hour {
		t.Fatalf("window = %+v, %v", w, ok)
	}
	if len(a.msgs) != 1 || !strings.Contains(a.msgs[0], "MAINTENANCE: acme-web") ||
		!strings.Contains(a.msgs[0], "opened by acme for 2h") || !strings.Contains(a.msgs[0], "server upgrade") || a.syncs != 1 {
		t.Fatalf("announcement = %q (syncs %d)", a.msgs, a.syncs)
	}
	if rec := do(srv, "POST", "/maintenance/start", form, client); rec.Code != http.StatusConflict {
		t.Errorf("second start = %d, want 409", rec.Code)
	}

	body = do(srv, "GET", "/monitor/acme-web", nil, client).Body.String()
	for _, want := range []string{"Maintenance until", "opened by acme: server upgrade", "End now", "Maintenance windows", ">running<"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page missing %q", want)
		}
	}
	if body := do(srv, "GET", "/", nil, client).Body.String(); !strings.Contains(body, `state maint`) {
		t.Error("the dashboard card should say maintenance")
	}

	rec = do(srv, "POST", "/maintenance/extend", url.Values{"monitor": {"acme-web"}, "hours": {"4"}}, client)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("extend = %d", rec.Code)
	}
	if w2, _, _ := st.ActiveMaintenance("acme-web", time.Now()); w2.End.Sub(w.End) < 119*time.Minute {
		t.Errorf("extended end = %v, was %v", w2.End, w.End)
	}
	if len(a.msgs) != 2 || !strings.Contains(a.msgs[1], "MAINTENANCE CHANGED: acme-web") {
		t.Errorf("extension announcement = %q", a.msgs)
	}

	rec = do(srv, "POST", "/maintenance/end", url.Values{"monitor": {"acme-web"}}, client)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("end = %d", rec.Code)
	}
	if _, ok, _ := st.ActiveMaintenance("acme-web", time.Now().Add(time.Second)); ok {
		t.Error("still running after End now")
	}
	if due, _ := st.MaintenanceToAnnounce(time.Now().Add(time.Second)); len(due) != 1 || due[0].EndedBy != "acme" {
		t.Errorf("end to announce = %+v", due)
	}
	if rec := do(srv, "POST", "/maintenance/end", url.Values{"monitor": {"acme-web"}}, client); rec.Code != http.StatusConflict {
		t.Errorf("ending twice = %d, want 409", rec.Code)
	}

	// Another client's probe: 404, nothing stored.
	form = url.Values{"monitor": {"globex-web"}, "hours": {"1"}, "reason": {"x"}}
	if rec := do(srv, "POST", "/maintenance/start", form, client); rec.Code != http.StatusNotFound {
		t.Errorf("out-of-scope start = %d, want 404", rec.Code)
	}
	if _, ok, _ := st.ActiveMaintenance("globex-web", time.Now()); ok {
		t.Error("a window was opened out of scope")
	}
	// Signed out: refused.
	if rec := do(srv, "POST", "/maintenance/start", form, nil); rec.Code == http.StatusSeeOther && strings.HasPrefix(rec.Header().Get("Location"), "/monitor") {
		t.Error("an anonymous request opened a window")
	}
}

// A failed check inside a window is marked on the page.
func TestMaintenanceMarksErrors(t *testing.T) {
	srv, st, admin, _ := perfServer(t)
	var a announced
	a.wire(srv, st)
	now := time.Now()
	if _, err := st.StartMaintenance("acme-web", "alice", "move", now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	st.InsertResult("local", "acme-web", now.Add(-30*time.Minute), false, 0, "connection refused")
	st.InsertResult("local", "acme-web", now.Add(-2*time.Hour), false, 0, "timeout")
	body := do(srv, "GET", "/monitor/acme-web", nil, admin).Body.String()
	if strings.Count(body, `pill maint" title="inside a maintenance window`) != 2 { // errors + recent checks
		t.Errorf("want the refused check marked twice (errors, recent checks), got %d",
			strings.Count(body, `pill maint" title="inside a maintenance window`))
	}
}

// Without the hub's wiring (an agent) nothing is offered.
func TestMaintenanceNotOnAgents(t *testing.T) {
	srv, _, admin, _ := perfServer(t)
	if body := do(srv, "GET", "/monitor/acme-web", nil, admin).Body.String(); strings.Contains(body, "maintenance window") {
		t.Error("an unwired node offers maintenance")
	}
	form := url.Values{"monitor": {"acme-web"}, "hours": {"1"}, "reason": {"x"}}
	if rec := do(srv, "POST", "/maintenance/start", form, admin); rec.Code != http.StatusNotFound {
		t.Errorf("start on an unwired node = %d, want 404", rec.Code)
	}
}

// The SLA report leaves a window's checks out and says so.
func TestSLAReportLeavesMaintenanceOut(t *testing.T) {
	cfg := &config.Config{
		Site: "hub", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{{Name: "web", Type: "http", URL: "http://h"}},
		Services: []config.Service{{Name: "web", Title: "Web", Members: []config.ServiceMember{{Site: "hub", Monitor: "web"}}}},
	}
	srv, st := newTestServer(t, cfg)
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	month := time.Now().Format("2006-01")
	if base.Format("2006-01") != month {
		t.Skip("month boundary within the last 2h")
	}
	for i := 0; i < 4; i++ {
		st.InsertResult("hub", "web", base.Add(time.Duration(i)*time.Minute), i != 0, 5*time.Millisecond, "refused")
	}
	if _, err := st.StartMaintenance("web", "acme", "datacenter move", base, base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.RollupHourlySince(base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	body := mustAuthGetBody(t, srv, st, "/admin/sla?service=web&month="+month)
	for _, want := range []string{"100.000%", "Maintenance windows", "datacenter move", "acme"} {
		if !strings.Contains(body, want) {
			t.Errorf("SLA report missing %q", want)
		}
	}
}
