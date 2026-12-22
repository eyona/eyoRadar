package check

import (
	"context"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

func intp(n int) *int { return &n }

// slowChecker takes wall-clock time but reports a much smaller true latency,
// like ping (spaced probes vs actual RTT).
type slowChecker struct{ reported time.Duration }

func (s slowChecker) Check(context.Context) (bool, string) {
	time.Sleep(30 * time.Millisecond)
	return true, ""
}
func (s slowChecker) Latency() time.Duration { return s.reported }

func TestRunOnceUsesReportedLatency(t *testing.T) {
	m := config.Monitor{Name: "p", Type: "ping", Timeout: config.Duration(time.Second)}

	// A LatencyReporter with a positive value overrides the wall-clock.
	r, _ := runOnce(context.Background(), "local", m, slowChecker{reported: 2 * time.Millisecond})
	if r.Latency != 2*time.Millisecond {
		t.Errorf("latency = %v, want the reported 2ms (not the ~30ms wall-clock)", r.Latency)
	}

	// A zero report falls back to the wall-clock (e.g. ping with no reply).
	r, _ = runOnce(context.Background(), "local", m, slowChecker{reported: 0})
	if r.Latency < 20*time.Millisecond {
		t.Errorf("latency = %v, want the wall-clock fallback (~30ms)", r.Latency)
	}
}

// flakyChecker fails the first n attempts, then succeeds.
type flakyChecker struct {
	failFirst int
	calls     int
}

func (f *flakyChecker) Check(context.Context) (bool, string) {
	f.calls++
	if f.calls <= f.failFirst {
		return false, "lookup example.com: server misbehaving"
	}
	return true, ""
}

// TestRetriesAbsorbTransientFailure: a blip that clears on retry is recorded as
// a success, so it does not enter the history as downtime and skew uptime.
func TestRetriesAbsorbTransientFailure(t *testing.T) {
	m := config.Monitor{Name: "web", Type: "http", Timeout: config.Duration(time.Second), Retries: intp(2)}

	c := &flakyChecker{failFirst: 1} // one blip, then fine
	r, complete := runOnce(context.Background(), "local", m, c)
	if !r.OK || !complete {
		t.Errorf("a transient failure should be absorbed by a retry, got %+v (complete=%v)", r, complete)
	}
	if c.calls != 2 {
		t.Errorf("attempts = %d, want 2 (one failure + one retry)", c.calls)
	}

	// A real outage still fails, after exhausting the retries, and says so.
	c = &flakyChecker{failFirst: 99}
	r, _ = runOnce(context.Background(), "local", m, c)
	if r.OK {
		t.Error("a persistent failure must still be recorded as down")
	}
	if c.calls != 3 { // 1 attempt + 2 retries
		t.Errorf("attempts = %d, want 3", c.calls)
	}
	if !strings.Contains(r.Message, "still failing after 2 retries") {
		t.Errorf("message should mention the retries: %q", r.Message)
	}

	// Retries: 0 keeps the previous behaviour — one attempt, no delay.
	m.Retries = intp(0)
	c = &flakyChecker{failFirst: 1}
	if r, _ := runOnce(context.Background(), "local", m, c); r.OK || c.calls != 1 {
		t.Errorf("without retries a single failure is recorded: ok=%v calls=%d", r.OK, c.calls)
	}
}

// TestRetriesStayInsideInterval: the retry sequence must never outlive the
// check interval — a stretched cadence during an outage would inflate
// count-based uptime and delay threshold alerts.
func TestRetriesStayInsideInterval(t *testing.T) {
	m := config.Monitor{
		Name: "web", Type: "http",
		Interval: config.Duration(3 * time.Second), // room for 1 retry (2s delay + 500ms attempt), not 2
		Timeout:  config.Duration(500 * time.Millisecond),
		Retries:  intp(5),
	}
	c := &flakyChecker{failFirst: 99}
	r, complete := runOnce(context.Background(), "local", m, c)
	if r.OK || !complete {
		t.Fatalf("persistent failure: ok=%v complete=%v", r.OK, complete)
	}
	if c.calls > 2 {
		t.Errorf("attempts = %d, want at most 2 — the rest no longer fit in the 3s interval", c.calls)
	}
	if !strings.Contains(r.Message, "still failing after 1 retries") {
		t.Errorf("message should count the retries actually run: %q", r.Message)
	}
}

// warnChecker passes while carrying a warning condition (Warner).
type warnChecker struct{ calls int }

func (w *warnChecker) Check(context.Context) (bool, string) { w.calls++; return true, "" }
func (w *warnChecker) Warning() string                      { return "TLS certificate expires in 13d (2026-09-22)" }

// TestWarningStaysOKAndNeverRetries: a warning is an OK result —
// it must not consume retries (the condition is a fact, not a network blip)
// and must reach the caller as up-with-warning, message included.
func TestWarningStaysOKAndNeverRetries(t *testing.T) {
	m := config.Monitor{Name: "web", Type: "http", Timeout: config.Duration(time.Second), Retries: intp(5)}
	c := &warnChecker{}
	r, complete := runOnce(context.Background(), "local", m, c)
	if !complete || !r.OK || !r.Warning {
		t.Fatalf("want ok+warning, got %+v (complete=%v)", r, complete)
	}
	if c.calls != 1 {
		t.Errorf("a warning must not trigger retries: %d calls", c.calls)
	}
	if !strings.Contains(r.Message, "TLS certificate expires") {
		t.Errorf("message should carry the condition: %q", r.Message)
	}
}

// TestCancelDuringRetryDelayIsNotRecorded: a sequence interrupted mid-retry has
// no verdict — recording its last failed attempt would turn the very blip the
// retry exists to absorb into downtime (this fires on every reload/probe edit,
// not just shutdown).
func TestCancelDuringRetryDelayIsNotRecorded(t *testing.T) {
	m := config.Monitor{Name: "web", Type: "http", Timeout: config.Duration(time.Second), Retries: intp(2)}
	ctx, cancel := context.WithCancel(context.Background())

	c := &flakyChecker{failFirst: 1} // would succeed on retry — but we cancel first
	go func() {
		time.Sleep(100 * time.Millisecond) // inside the 2s retry delay
		cancel()
	}()
	r, complete := runOnce(ctx, "local", m, c)
	if complete {
		t.Errorf("a cancelled retry sequence must not be recorded, got complete=true (%+v)", r)
	}
}
