package hub

import (
	"context"
	"testing"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/check"
	"eyoradar/internal/config"
)

func TestManagerReconcile(t *testing.T) {
	now := time.Now()
	srv := fakeAgent(t, "tok", api.Payload{
		Site: "ext", Results: []api.Result{{Monitor: "api", CheckedAt: now, OK: true}},
	})
	agent := config.Agent{Site: "ext", URL: srv.URL, Token: "tok", PollInterval: config.Duration(40 * time.Millisecond)}

	out := make(chan check.Result, 16)
	m := NewManager(out)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m.Reconcile(ctx, []config.Agent{agent})
	if m.Count() != 1 {
		t.Fatalf("count = %d, want 1", m.Count())
	}
	select {
	case r := <-out:
		if r.Site != "ext" || r.Monitor != "api" {
			t.Errorf("unexpected result %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no polled result")
	}

	// Reconciling with the same agent is a no-op (same hash).
	m.Reconcile(ctx, []config.Agent{agent})
	if m.Count() != 1 {
		t.Fatalf("count after same reconcile = %d", m.Count())
	}

	// Removing it stops the poller.
	m.Reconcile(ctx, nil)
	if m.Count() != 0 {
		t.Fatalf("count after removal = %d", m.Count())
	}
	m.StopAll()
}
