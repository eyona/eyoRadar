package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// seeded builds a store holding one of everything the export must carry.
func seeded(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// Routed at the probe (as the first-run seed materialises it), so a
	// probes-only snapshot must strip the reference to stay loadable elsewhere.
	if err := st.UpsertMonitor("web", "http", "Web", "name: web\ntype: http\nurl: http://x\ngroup: Web\nalerts: [alice]\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertMonitor("mx", "http", "Mail", "name: mx\ntype: http\nurl: http://y\ngroup: Mail\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMonitorEnabled("mx", false); err != nil { // disabled on purpose
		t.Fatal(err)
	}
	if err := st.SaveSettings(store.Settings{
		SiteTitle: "Eyona", Description: "Monitors the Eyona fleet", Consolidation: "any-up",
		DefaultInterval: "45s", DefaultTimeout: "7s", DefaultFailureThreshold: 4,
		DefaultRetries: 2, DefaultRealert: "30m", DefaultAlerts: []string{"alice"},
		AutoServiceByName: true,
		ResultsRetention:  "720h", IncidentsRetention: "8760h", SuccessRetention: "168h",
	}); err != nil {
		t.Fatal(err)
	}
	// The secret stays a ${VAR} reference in the database.
	if err := st.UpsertAlert(store.AlertRow{
		Name: "alice", Type: "signal", URL: "https://api:${SIGNAL_TOKEN}@sig.example.com/v2/send",
		Number: "+33600000000", Recipients: []string{"+33600000000"},
		FallbackURLs: []string{"https://api:${SIGNAL_TOKEN}@sig2.example.com/v2/send"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAlertRoute(store.AlertRouteRow{Selector: "clients/acme", Alerts: []string{"alice"}, Replace: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAgent(store.AgentRow{
		Site: "edge2", URL: "https://probe-ca.example.com", Token: "tok",
		PollInterval: "30s", StaleAfter: "2m",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateService("mail", "Mail"); err != nil {
		t.Fatal(err)
	}
	svc, err := st.GetService("mail")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServiceMember(svc.ID, "hub", "mx"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServiceMember(svc.ID, "edge2", "mx"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateStatusPage("eyona", "Eyona"); err != nil {
		t.Fatal(err)
	}
	page, err := st.GetStatusPage("eyona")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddPageService(page.ID, "mail"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPageMonitor(page.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetDefaultPage("eyona"); err != nil {
		t.Fatal(err)
	}
	return st
}

// loadSnapshot writes a snapshot to disk and loads it the way a node would on
// first start — the real restore path, strict field checking included.
func loadSnapshot(t *testing.T, doc []byte) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.yaml")
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("snapshot does not load back: %v\n---\n%s", err, doc)
	}
	return cfg
}

func TestSnapshotFullRoundTrips(t *testing.T) {
	st := seeded(t)
	doc, err := Snapshot(st, Full)
	if err != nil {
		t.Fatal(err)
	}

	// Secrets are exported as stored, not expanded.
	if !strings.Contains(string(doc), "${SIGNAL_TOKEN}") {
		t.Error("alert secret should stay a ${VAR} reference in the snapshot")
	}
	// Node identity must never leak into a snapshot.
	for _, key := range []string{"listen:", "database:", "agent_token:", "role:", "retention:"} {
		if strings.Contains(string(doc), "\n"+key) {
			t.Errorf("snapshot leaks node identity %q", key)
		}
	}

	t.Setenv("SIGNAL_TOKEN", "s3cret")
	cfg := loadSnapshot(t, doc)

	if cfg.SiteTitle != "Eyona" || cfg.Consolidation != "any-up" || !cfg.AutoServiceByName {
		t.Errorf("settings lost: %+v", cfg)
	}
	if cfg.Description != "Monitors the Eyona fleet" {
		t.Errorf("description lost: %q", cfg.Description)
	}
	if cfg.Defaults.FailureThreshold != 4 || cfg.Defaults.Interval.D().String() != "45s" {
		t.Errorf("defaults lost: %+v", cfg.Defaults)
	}
	if cfg.Defaults.Retries != 2 {
		t.Errorf("default retries lost: %d, want 2 — a restore would silently disable retries", cfg.Defaults.Retries)
	}
	if cfg.ResultsRetention.D().String() != "720h0m0s" || cfg.IncidentsRetention.D().String() != "8760h0m0s" {
		t.Errorf("retention lost: %v / %v", cfg.ResultsRetention, cfg.IncidentsRetention)
	}
	if cfg.SuccessRetention.D().String() != "168h0m0s" {
		t.Errorf("success retention lost: %v", cfg.SuccessRetention)
	}
	if len(cfg.Monitors) != 2 {
		t.Fatalf("monitors = %d, want 2", len(cfg.Monitors))
	}
	byName := map[string]config.Monitor{}
	for _, m := range cfg.Monitors {
		byName[m.Name] = m
	}
	if byName["web"].Group != "Web" || !byName["web"].IsEnabled() {
		t.Errorf("web monitor lost: %+v", byName["web"])
	}
	if byName["mx"].IsEnabled() {
		t.Error("mx was disabled and must come back disabled")
	}
	a, ok := cfg.Alerts["alice"]
	if !ok || a.Type != "signal" || !strings.Contains(a.URL, "s3cret") {
		t.Errorf("alert lost or not expandable on load: %+v", a)
	}
	if len(a.FallbackURLs) != 1 || !strings.Contains(a.FallbackURLs[0], "sig2.example.com") {
		t.Errorf("HA fallback gateway lost: %+v", a.FallbackURLs)
	}
	if len(cfg.AlertRoutes) != 1 || cfg.AlertRoutes[0].Match != "clients/acme" || !cfg.AlertRoutes[0].Replace ||
		len(cfg.AlertRoutes[0].Alerts) != 1 || cfg.AlertRoutes[0].Alerts[0] != "alice" {
		t.Errorf("alert route lost: %+v", cfg.AlertRoutes)
	}
	if len(cfg.Agents) != 1 || cfg.Agents[0].Site != "edge2" || cfg.Agents[0].StaleAfter.D().String() != "2m0s" {
		t.Errorf("agent lost: %+v", cfg.Agents)
	}
	if len(cfg.Services) != 1 || len(cfg.Services[0].Members) != 2 {
		t.Fatalf("service lost: %+v", cfg.Services)
	}
	if cfg.Services[0].Name != "mail" || cfg.Services[0].Members[0].Monitor != "mx" {
		t.Errorf("service members lost: %+v", cfg.Services[0])
	}
	if len(cfg.StatusPages) != 1 {
		t.Fatalf("status page lost: %+v", cfg.StatusPages)
	}
	p := cfg.StatusPages[0]
	if p.Slug != "eyona" || !p.Default || len(p.Services) != 1 || len(p.Monitors) != 1 {
		t.Errorf("status page lost detail: %+v", p)
	}
}

func TestSnapshotProbesOnly(t *testing.T) {
	st := seeded(t)
	doc, err := Snapshot(st, Probes)
	if err != nil {
		t.Fatal(err)
	}
	cfg := loadSnapshot(t, doc)

	if len(cfg.Monitors) != 2 {
		t.Errorf("probes-only should carry the probes: %d", len(cfg.Monitors))
	}
	// loadSnapshot already ran the strict loader, which rejects a probe pointing
	// at an undefined alert channel — so reaching here proves the routing was
	// stripped. Assert it explicitly too.
	for _, m := range cfg.Monitors {
		if len(m.Alerts) != 0 {
			t.Errorf("probe %q kept alert routing %v in a probes-only snapshot", m.Name, m.Alerts)
		}
	}
	// Nothing else: no alerting, no agents, no services, no pages, no settings.
	if len(cfg.Alerts) != 0 || len(cfg.Agents) != 0 || len(cfg.Services) != 0 || len(cfg.StatusPages) != 0 {
		t.Errorf("probes-only carried more than probes: %+v", cfg)
	}
	for _, key := range []string{"alerts:", "alert_routes:", "agents:", "services:", "status_pages:", "site_title:"} {
		if strings.Contains(string(doc), "\n"+key) {
			t.Errorf("probes-only snapshot contains %q", key)
		}
	}
}

func TestParseScopeRejectsGarbage(t *testing.T) {
	if _, err := ParseScope("everything"); err == nil {
		t.Error("expected an error for an unknown scope")
	}
}
