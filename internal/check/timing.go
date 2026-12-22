package check

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Timing is one detailed web-performance measurement of an http probe: a cold
// fetch of the whole page, broken down by phase. It travels the results
// pipeline inside a Result (see Result.Timing) but is not an availability
// sample — it never touches status, uptime or alerting.
//
// Phases are summed across redirect hops, so a site redirecting http → https
// or / → /fr/ is measured the way a browser pays for it.
type Timing struct {
	DNS       time.Duration // name resolution
	Connect   time.Duration // TCP handshake
	TLS       time.Duration // TLS handshake
	Server    time.Duration // request written → first response byte: the application's time (plus one RTT)
	Transfer  time.Duration // first → last byte of the body
	Total     time.Duration // wall clock, start to last byte
	Status    int           // final HTTP status (0 when the fetch failed)
	Proto     string        // HTTP/1.1, HTTP/2.0
	Bytes     int64         // body bytes on the wire (compressed when the server compresses)
	Redirects int
	Cache     string // cache-related response headers, "Name: value; …" ("" when none)
	Error     string // why the measurement failed or stopped early ("" on success)
}

// Timer is implemented by checks that can take a Timing (http). Like Warner it
// is an optional interface, so the Checker signature stays stable. It must be
// safe to call concurrently with Check.
type Timer interface {
	Timing(ctx context.Context) Timing
}

// maxTimingBytes caps the body read by a timing measurement: far above any
// sane HTML page, low enough that a misconfigured URL (an ISO image) is cut.
const maxTimingBytes = 32 << 20

// cacheHeaders are the response headers that tell whether a page came from a
// cache — the first thing to know when reading a server time.
var cacheHeaders = []string{
	"X-Drupal-Cache", "X-Drupal-Dynamic-Cache", "X-Cache", "X-Cache-Status",
	"X-Varnish-Cache", "CF-Cache-Status", "X-Proxy-Cache", "Age",
}

// Timing implements Timer: a fresh connection (no keep-alive, so DNS, TCP and
// TLS are paid again), browser-like Accept headers, the whole body read.
func (c *httpCheck) Timing(ctx context.Context) Timing {
	var t Timing
	target := c.url
	if c.cacheBust {
		target = cacheBusted(target, time.Now())
	}
	req, err := http.NewRequestWithContext(ctx, c.method, target, nil)
	if err != nil {
		t.Error = err.Error()
		return t
	}
	// Browser-like defaults; the probe's own headers win (a cookie, a UA).
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	req.Header.Set("User-Agent", "eyoRadar-timings/1 (+https://eyona.com)")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}

	// Hooks fire from the transport's goroutines; one mutex keeps the sums
	// coherent across hops.
	var (
		mu                                     sync.Mutex
		dnsAt, connAt, tlsAt, wroteAt, firstAt time.Time
	)
	span := func(from *time.Time, into *time.Duration) {
		mu.Lock()
		if !from.IsZero() {
			*into += time.Since(*from)
			*from = time.Time{}
		}
		mu.Unlock()
	}
	mark := func(at *time.Time) { mu.Lock(); *at = time.Now(); mu.Unlock() }
	trace := &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { mark(&dnsAt) },
		DNSDone:           func(httptrace.DNSDoneInfo) { span(&dnsAt, &t.DNS) },
		ConnectStart:      func(string, string) { mark(&connAt) },
		ConnectDone:       func(string, string, error) { span(&connAt, &t.Connect) },
		TLSHandshakeStart: func() { mark(&tlsAt) },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { span(&tlsAt, &t.TLS) },
		WroteRequest:      func(httptrace.WroteRequestInfo) { mark(&wroteAt) },
		GotFirstResponseByte: func() {
			span(&wroteAt, &t.Server)
			mark(&firstAt)
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.DisableCompression = true // Accept-Encoding is ours: count wire bytes, don't inflate
	if c.timingTLS != nil {
		tr.TLSClientConfig = c.timingTLS
	} else if c.insecure { // measured like it is checked, or timings fail on a passing probe
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return http.ErrUseLastResponse
			}
			// The client drains a redirect's (tiny) body itself; only the final
			// page's transfer is measured.
			mu.Lock()
			t.Redirects = len(via)
			firstAt = time.Time{}
			mu.Unlock()
			return nil
		},
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		mu.Lock() // a losing parallel dial may still be reporting
		defer mu.Unlock()
		t.Total = time.Since(start)
		t.Error = err.Error()
		return t
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxTimingBytes))
	span(&firstAt, &t.Transfer)
	mu.Lock()
	defer mu.Unlock()
	t.Total = time.Since(start)
	t.Status, t.Proto, t.Bytes = resp.StatusCode, resp.Proto, n
	if err != nil {
		t.Error = "reading body: " + err.Error()
	} else if n == maxTimingBytes {
		t.Error = "body truncated at " + strconv.Itoa(maxTimingBytes>>20) + " MiB"
	}
	t.Cache = cacheSummary(resp.Header)
	return t
}

// cacheBusted adds a unique query parameter so caches keyed on the URL miss.
func cacheBusted(raw string, at time.Time) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("_eyoradar", strconv.FormatInt(at.UnixNano(), 36))
	u.RawQuery = q.Encode()
	return u.String()
}

func cacheSummary(h http.Header) string {
	var parts []string
	for _, name := range cacheHeaders {
		if v := h.Get(name); v != "" {
			if len(v) > 60 {
				v = v[:60]
			}
			parts = append(parts, name+": "+v)
		}
	}
	return strings.Join(parts, "; ")
}
