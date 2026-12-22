package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func timedCfg() *config.Config {
	return &config.Config{
		Site: "local", AgentToken: "s3cret", Consolidation: "all-up", SiteTitle: "t",
		Monitors: []config.Monitor{
			{Name: "site", Type: "http", URL: "https://h", Timings: config.Duration(15 * time.Minute)},
			{Name: "plain", Type: "http", URL: "https://p"},
		},
	}
}

func seedTimings(t *testing.T, st *store.Store, n int) {
	t.Helper()
	now := time.Now()
	for i := 0; i < n; i++ {
		if err := st.InsertTiming("local", "site", store.TimingRow{
			Time: now.Add(-time.Duration(n-i) * 15 * time.Minute), Status: 200, Proto: "HTTP/2.0",
			DNS: 2 * time.Millisecond, Connect: 5 * time.Millisecond, TLS: 12 * time.Millisecond,
			Server: time.Duration(100+i) * time.Millisecond, Transfer: 8 * time.Millisecond,
			Total: time.Duration(127+i) * time.Millisecond, Bytes: 48 << 10, Cache: "X-Drupal-Cache: MISS",
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetailShowsWebPerformance(t *testing.T) {
	srv, st := newTestServer(t, timedCfg())
	st.InsertResult("local", "site", time.Now(), true, 90*time.Millisecond, "")
	st.InsertResult("local", "plain", time.Now(), true, 90*time.Millisecond, "")
	seedTimings(t, st, 20)

	body := mustAuthGetBody(t, srv, st, "/monitor/site")
	for _, want := range []string{"Web performance", "page load time by phase", "X-Drupal-Cache: MISS", "48 KB", "HTTP/2.0", "20 measurements"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page should show %q", want)
		}
	}
	// p50 of server 100..119ms (nearest rank) and the median total.
	if !strings.Contains(body, "<td>110ms</td>") {
		t.Errorf("server p50 should read 110ms:\n%s", snippet(body))
	}
	if body := mustAuthGetBody(t, srv, st, "/monitor/plain"); strings.Contains(body, "Web performance") {
		t.Error("a probe without timings must not show the section")
	}
}

func TestResultsAPIReportsLatestTiming(t *testing.T) {
	srv, st := newTestServer(t, timedCfg())
	st.InsertResult("local", "site", time.Now(), true, time.Millisecond, "")
	seedTimings(t, st, 3)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/results", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var p api.Payload
	if err := json.NewDecoder(rec.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	if len(p.Timings) != 1 || p.Timings[0].Monitor != "site" || p.Timings[0].ServerUS != 102_000 || p.Timings[0].Cache != "X-Drupal-Cache: MISS" {
		t.Errorf("timings = %+v", p.Timings)
	}
}
