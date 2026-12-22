package check

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"eyoradar/internal/config"
)

func httpMon(name, url string) config.Monitor {
	return config.Monitor{
		Name: name, Type: "http", URL: url, Method: "GET",
		Interval: config.Duration(30 * time.Millisecond),
		Timeout:  config.Duration(time.Second),
	}
}

func TestSupervisorReconcile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	out := make(chan Result, 16)
	sup := NewSupervisor("local", out)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start one monitor; it should run and produce a result tagged "local".
	sup.Reconcile(ctx, []config.Monitor{httpMon("a", srv.URL)})
	if sup.Count() != 1 {
		t.Fatalf("count = %d, want 1", sup.Count())
	}
	select {
	case r := <-out:
		if r.Monitor != "a" || r.Site != "local" || !r.OK {
			t.Errorf("unexpected result %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no result produced")
	}

	// Reconcile to the empty set: the checker is stopped.
	sup.Reconcile(ctx, nil)
	if sup.Count() != 0 {
		t.Fatalf("count after removal = %d, want 0", sup.Count())
	}

	// A monitor that fails to build is skipped, not fatal.
	bad := httpMon("bad", srv.URL)
	bad.BodyRegex = "(" // invalid regex → New errors
	sup.Reconcile(ctx, []config.Monitor{bad})
	if sup.Count() != 0 {
		t.Fatalf("broken monitor should not run, count = %d", sup.Count())
	}

	sup.StopAll()
}

func TestSupervisorUnchangedNoRestart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	out := make(chan Result, 64)
	sup := NewSupervisor("local", out)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := httpMon("a", srv.URL)
	sup.Reconcile(ctx, []config.Monitor{m})
	// Reconciling with the identical config must be a no-op (same hash).
	sup.Reconcile(ctx, []config.Monitor{m})
	if sup.Count() != 1 {
		t.Fatalf("count = %d, want 1", sup.Count())
	}
	sup.StopAll()
	if sup.Count() != 0 {
		t.Fatalf("count after StopAll = %d, want 0", sup.Count())
	}
}
