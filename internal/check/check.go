// Package check defines the monitor probes and the per-monitor scheduler loop.
package check

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"eyoradar/internal/config"
)

// Result of a single execution of a check.
type Result struct {
	Site    string // which site produced this result; "local" for own monitors
	Monitor string
	Time    time.Time
	OK      bool
	// Warning marks an OK result carrying a condition worth surfacing — the
	// target works, but someone must act before it stops (a TLS certificate
	// nearing expiry). A warning is never a failure: it does not open
	// incidents, trigger retries or degrade availability figures.
	Warning bool
	Latency time.Duration
	Message string // empty on plain success; the warning or failure reason otherwise
	// Timing, when set, makes this a web-performance sample, NOT an availability
	// result: OK, Warning, Latency and Message are meaningless, and the consumer
	// stores it apart without feeding the alert engine or the uptime history.
	// It shares the pipeline only to keep a single SQLite writer.
	Timing *Timing
}

// Checker runs one probe. Implementations must honor ctx cancellation.
type Checker interface {
	Check(ctx context.Context) (ok bool, message string)
}

// Warner is implemented by checks that can pass WITH a warning (like
// LatencyReporter, an optional read-after-Check interface so the Checker
// signature stays stable). Warning returns the condition observed by the last
// Check, or "" — meaningful only after a successful Check, from the same
// goroutine.
type Warner interface {
	Warning() string
}

// LatencyReporter is implemented by checks whose meaningful latency differs from
// the wall-clock duration of Check — notably ping, which spaces its count probes
// apart, so the call takes far longer than the actual round-trip. When a checker
// implements this and reports a positive value, it overrides the measured
// wall-clock as the recorded latency.
type LatencyReporter interface {
	Latency() time.Duration
}

// New builds a Checker from a validated monitor config.
func New(m config.Monitor) (Checker, error) {
	var (
		c   Checker
		err error
	)
	switch m.Type {
	case "http":
		c, err = newHTTPCheck(m)
	case "websocket":
		c, err = newWSCheck(m)
	case "postgres":
		c, err = newSQLCheck("pgx", m)
	case "oracle":
		c, err = newSQLCheck("oracle", m)
	case "ping":
		c, err = newPingCheck(m)
	case "tcp":
		c, err = newTCPCheck(m)
	case "redis":
		c, err = newRedisCheck(m)
	case "elasticsearch":
		c, err = newESCheck(m)
	case "prometheus":
		c, err = newPromCheck(m)
	case "smtp":
		c, err = newSMTPCheck(m)
	case "imap":
		c, err = newIMAPCheck(m)
	case "pop":
		c, err = newPOPCheck(m)
	case "dns":
		c, err = newDNSCheck(m)
	case "carp":
		c, err = newCARPCheck(m)
	case "bgp":
		c, err = newBGPCheck(m)
	default:
		err = fmt.Errorf("unknown type %q", m.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("monitor %q: %w", m.Name, err)
	}
	return c, nil
}

// Run owns one monitor: an immediate first check (with a small jitter so many
// monitors don't stampede at startup), then a ticker at the configured
// interval. Each check gets its own timeout context; the Result is sent on out,
// tagged with site (own monitors use "local").
func Run(ctx context.Context, site string, m config.Monitor, c Checker, out chan<- Result) {
	// An http probe with timings also samples its web performance, on its own
	// cadence; Run returns only once that loop is done too.
	if tm, ok := c.(Timer); ok && m.Timings.D() > 0 {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			runTimings(ctx, site, m, tm, out)
		}()
		defer wg.Wait()
	}
	jitter := time.Duration(rand.Int63n(int64(m.Interval.D()/10) + 1))
	select {
	case <-time.After(jitter):
	case <-ctx.Done():
		return
	}

	ticker := time.NewTicker(m.Interval.D())
	defer ticker.Stop()
	for {
		r, complete := runOnce(ctx, site, m, c)
		if !complete {
			// Cancelled mid-retry (shutdown, reload, probe edit): the sequence
			// never finished, so recording its last failed attempt would turn the
			// very blip retries exist to absorb into false downtime.
			return
		}
		select {
		case out <- r:
		case <-ctx.Done():
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// minTimingTimeout is the floor of a timing measurement's deadline: it reads a
// whole page over a cold connection, so the availability timeout (10s by
// default) can be too tight — a measurement that slow is itself the finding.
const minTimingTimeout = 30 * time.Second

// runTimings takes one Timing every m.Timings, the first soon after start (a
// tenth of the interval at most, so probes sharing a cadence spread out).
func runTimings(ctx context.Context, site string, m config.Monitor, tm Timer, out chan<- Result) {
	every := m.Timings.D()
	select {
	case <-time.After(time.Duration(rand.Int63n(int64(every/10) + 1))):
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		timeout := max(m.Timeout.D(), minTimingTimeout)
		cctx, cancel := context.WithTimeout(ctx, timeout)
		at := time.Now()
		t := tm.Timing(cctx)
		cancel()
		if ctx.Err() != nil {
			return // stopped mid-measurement: the sample is not meaningful
		}
		select {
		case out <- Result{Site: site, Monitor: m.Name, Time: at, Timing: &t}:
		case <-ctx.Done():
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// retryDelay spaces a retry from the attempt that failed: long enough to ride
// out a momentary blip, short enough to stay well inside a check interval.
const retryDelay = 2 * time.Second

// runOnce produces one recorded result. With retries a failing check is re-run
// before the failure is recorded, so a transient blip — a flaky resolver, a
// dropped packet — does not enter the history as downtime and skew uptime.
// Only the final attempt is recorded; a failure that survived retries says so
// in its message.
//
// The sequence never outlives the check interval: a retry only starts when its
// delay plus a full-timeout attempt still fits, so during an outage results
// keep landing at the configured cadence (a stretched cadence would inflate
// count-based uptime and delay threshold alerts).
//
// complete is false when cancellation interrupted the sequence before its
// verdict — the caller must not record the half-measured failure.
func runOnce(ctx context.Context, site string, m config.Monitor, c Checker) (r Result, complete bool) {
	retries := m.RetryCount()
	start := time.Now()
	tried := 0
	for {
		r = attempt(ctx, site, m, c)
		if r.OK || tried >= retries {
			break
		}
		if d := m.Interval.D(); d > 0 && time.Since(start)+retryDelay+m.Timeout.D() > d {
			break // no room left in the interval for another attempt
		}
		select {
		case <-time.After(retryDelay):
		case <-ctx.Done():
			return r, false
		}
		tried++
	}
	if tried > 0 && !r.OK && r.Message != "" {
		r.Message = fmt.Sprintf("%s (still failing after %d retries)", r.Message, tried)
	}
	return r, true
}

// attempt runs the check once, under its own timeout.
func attempt(ctx context.Context, site string, m config.Monitor, c Checker) Result {
	cctx, cancel := context.WithTimeout(ctx, m.Timeout.D())
	defer cancel()
	start := time.Now()
	ok, msg := c.Check(cctx)
	latency := time.Since(start)
	// A check may report a truer latency than the wall-clock (e.g. ping's RTT).
	if lr, isLR := c.(LatencyReporter); isLR {
		if d := lr.Latency(); d > 0 {
			latency = d
		}
	}
	r := Result{
		Site:    site,
		Monitor: m.Name,
		Time:    start,
		OK:      ok,
		Latency: latency,
		Message: msg,
	}
	if ok {
		if wr, isWarner := c.(Warner); isWarner {
			if w := wr.Warning(); w != "" {
				r.Warning, r.Message = true, w
			}
		}
	}
	return r
}
