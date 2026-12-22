package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/check"
	"eyoradar/internal/config"
)

func fakeAgent(t *testing.T, token string, payload api.Payload) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/results" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func agentCfg(url, token string) config.Agent {
	return config.Agent{Site: "edge", URL: url, Token: token, PollInterval: config.Duration(time.Second)}
}

func TestPollerReapReceivesPayloadSet(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	srv := fakeAgent(t, "tok", api.Payload{
		Site: "edge", GeneratedAt: now,
		Results: []api.Result{
			{Monitor: "api", CheckedAt: now, OK: true},
			{Monitor: "db", CheckedAt: now, OK: true},
		},
	})
	p := NewPoller(agentCfg(srv.URL, "tok"))
	var gotSite string
	var gotSet map[string]struct{}
	p.SetReaper(func(site string, present map[string]struct{}) {
		gotSite, gotSet = site, present
	})

	out := make(chan check.Result, 8)
	p.poll(context.Background(), out)

	if gotSite != "edge" {
		t.Errorf("reap site = %q", gotSite)
	}
	if _, ok := gotSet["api"]; !ok {
		t.Error("reap set missing api")
	}
	if _, ok := gotSet["db"]; !ok {
		t.Error("reap set missing db")
	}
	if len(gotSet) != 2 {
		t.Errorf("reap set size = %d, want 2", len(gotSet))
	}
}

func TestPollerFetchAndTag(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	srv := fakeAgent(t, "s3cret", api.Payload{
		Site: "edge", GeneratedAt: now,
		Results: []api.Result{
			{Monitor: "api", CheckedAt: now, OK: true, LatencyMS: 12},
			{Monitor: "db", CheckedAt: now, OK: false, LatencyMS: 5, Message: "boom"},
		},
	})
	p := NewPoller(agentCfg(srv.URL, "s3cret"))
	payload, err := p.fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := p.collect(payload)
	if len(got) != 2 {
		t.Fatalf("got %d results", len(got))
	}
	for _, r := range got {
		if r.Site != "edge" {
			t.Errorf("result not tagged with site: %+v", r)
		}
	}
	if got[0].Latency != 12*time.Millisecond {
		t.Errorf("latency = %v", got[0].Latency)
	}
}

func TestPollerDedup(t *testing.T) {
	now := time.Now()
	p := NewPoller(agentCfg("http://x", "t"))

	first := &api.Payload{Results: []api.Result{{Monitor: "api", CheckedAt: now, OK: true}}}
	if got := p.collect(first); len(got) != 1 {
		t.Fatalf("first poll should yield 1, got %d", len(got))
	}
	// Same checked_at again: already ingested, nothing new.
	if got := p.collect(first); len(got) != 0 {
		t.Fatalf("re-poll of same sample should yield 0, got %d", len(got))
	}
	// A newer sample flows through.
	newer := &api.Payload{Results: []api.Result{{Monitor: "api", CheckedAt: now.Add(time.Second), OK: false}}}
	if got := p.collect(newer); len(got) != 1 {
		t.Fatalf("newer sample should yield 1, got %d", len(got))
	}
}

func TestPollerUnauthorized(t *testing.T) {
	srv := fakeAgent(t, "right", api.Payload{})
	p := NewPoller(agentCfg(srv.URL, "wrong"))
	if _, err := p.fetch(context.Background()); err == nil {
		t.Fatal("expected auth failure")
	}
}

func TestCollectForwardsTimingsOnce(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	p := NewPoller(agentCfg("http://x", "tok"))
	payload := &api.Payload{Site: "edge", Timings: []api.Timing{{
		Monitor: "site", MeasuredAt: now, Status: 200, DNSUS: 800, ServerUS: 42_000, TotalUS: 60_000,
		Bytes: 1234, Cache: "X-Cache: HIT",
	}}}
	got := p.collect(payload)
	if len(got) != 1 || got[0].Timing == nil {
		t.Fatalf("collect = %+v", got)
	}
	r := got[0]
	if r.Site != "edge" || r.Monitor != "site" || !r.Time.Equal(now) {
		t.Errorf("result = %+v", r)
	}
	if r.Timing.Server != 42*time.Millisecond || r.Timing.DNS != 800*time.Microsecond || r.Timing.Cache != "X-Cache: HIT" {
		t.Errorf("timing = %+v", *r.Timing)
	}
	// The agent keeps reporting the same latest sample until the next one.
	if again := p.collect(payload); len(again) != 0 {
		t.Errorf("same sample forwarded twice: %+v", again)
	}
}
