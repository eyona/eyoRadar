package check

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// timingServer redirects / to /page, which takes serverDelay before answering
// with a 50 KB body and a Drupal cache header. It counts new connections and
// records the first request's query.
func timingServer(t *testing.T, serverDelay time.Duration) (*httptest.Server, *int64, *string) {
	t.Helper()
	var conns int64
	var mu sync.Mutex
	var firstQuery string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			mu.Lock()
			if firstQuery == "" {
				firstQuery = r.URL.RawQuery
			}
			mu.Unlock()
			http.Redirect(w, r, "/page", http.StatusFound)
		case "/page":
			time.Sleep(serverDelay)
			w.Header().Set("X-Drupal-Cache", "MISS")
			w.Header().Set("Age", "0")
			w.Write([]byte(strings.Repeat("x", 50_000)))
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			atomic.AddInt64(&conns, 1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &conns, &firstQuery
}

func TestTimingBreaksDownAColdFetch(t *testing.T) {
	srv, conns, firstQuery := timingServer(t, 40*time.Millisecond)
	c, err := newHTTPCheck(config.Monitor{Name: "site", Type: "http", URL: srv.URL + "/", Method: "GET", CacheBust: true})
	if err != nil {
		t.Fatal(err)
	}
	c.timingTLS = srv.Client().Transport.(*http.Transport).TLSClientConfig

	tm := c.Timing(context.Background())
	if tm.Error != "" {
		t.Fatalf("timing error: %s", tm.Error)
	}
	if tm.Status != 200 || tm.Redirects != 1 || tm.Bytes != 50_000 {
		t.Errorf("status %d, redirects %d, bytes %d; want 200, 1, 50000", tm.Status, tm.Redirects, tm.Bytes)
	}
	if tm.Server < 40*time.Millisecond {
		t.Errorf("server %v should include the 40ms the page takes", tm.Server)
	}
	if tm.Connect <= 0 || tm.TLS <= 0 {
		t.Errorf("connect %v, tls %v: a cold fetch pays both", tm.Connect, tm.TLS)
	}
	if sum := tm.DNS + tm.Connect + tm.TLS + tm.Server + tm.Transfer; sum > tm.Total {
		t.Errorf("phases %v exceed the total %v", sum, tm.Total)
	}
	if !strings.Contains(tm.Cache, "X-Drupal-Cache: MISS") || !strings.Contains(tm.Cache, "Age: 0") {
		t.Errorf("cache summary = %q", tm.Cache)
	}
	if !strings.Contains(*firstQuery, "_eyoradar=") {
		t.Errorf("cache_bust should add a unique parameter, query = %q", *firstQuery)
	}

	// Every measurement is cold: a second one opens new connections again
	// (one per hop, keep-alive disabled) and pays TLS again.
	before := atomic.LoadInt64(conns)
	tm2 := c.Timing(context.Background())
	if got := atomic.LoadInt64(conns) - before; got < 1 {
		t.Errorf("second measurement opened %d connections, want a fresh one", got)
	}
	if tm2.TLS <= 0 {
		t.Error("second measurement should pay the TLS handshake again")
	}
}

func TestTimingReportsFailure(t *testing.T) {
	c, _ := newHTTPCheck(config.Monitor{Name: "x", Type: "http", URL: "http://127.0.0.1:1/", Method: "GET"})
	tm := c.Timing(context.Background())
	if tm.Status != 0 || tm.Error == "" {
		t.Errorf("unreachable target: status %d, error %q", tm.Status, tm.Error)
	}
}

// timedChecker is an always-up check that also yields a fixed Timing.
type timedChecker struct{ timings int64 }

func (*timedChecker) Check(context.Context) (bool, string) { return true, "" }
func (c *timedChecker) Timing(context.Context) Timing {
	atomic.AddInt64(&c.timings, 1)
	return Timing{Status: 200, Server: 12 * time.Millisecond, Total: 20 * time.Millisecond}
}

func TestRunEmitsTimingsApartFromResults(t *testing.T) {
	m := config.Monitor{Name: "site", Type: "http", Interval: config.Duration(200 * time.Millisecond),
		Timeout: config.Duration(time.Second), Timings: config.Duration(30 * time.Millisecond)}
	out := make(chan Result, 16)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx, "local", m, &timedChecker{}, out); close(done) }()

	var results, timings int
	deadline := time.After(2 * time.Second)
	for results < 1 || timings < 2 {
		select {
		case r := <-out:
			if r.Timing != nil {
				timings++
				if r.Timing.Server != 12*time.Millisecond || r.Monitor != "site" || r.Site != "local" {
					t.Errorf("timing result = %+v / %+v", r, *r.Timing)
				}
			} else {
				results++
			}
		case <-deadline:
			t.Fatalf("got %d results and %d timings", results, timings)
		}
	}
	cancel()
	select {
	case <-done: // Run waits for its timing loop before returning
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRunWithoutTimingsEmitsNone(t *testing.T) {
	m := config.Monitor{Name: "site", Type: "http", Interval: config.Duration(20 * time.Millisecond), Timeout: config.Duration(time.Second)}
	out := make(chan Result, 64)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	c := &timedChecker{}
	Run(ctx, "local", m, c, out)
	if n := atomic.LoadInt64(&c.timings); n != 0 {
		t.Errorf("timings disabled, yet %d measurements were taken", n)
	}
}
