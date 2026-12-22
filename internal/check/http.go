package check

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"eyoradar/internal/config"
)

const maxBodyBytes = 1 << 20 // regex matching is capped at 1 MiB of body

type httpCheck struct {
	url            string
	method         string
	headers        map[string]string
	expectStatus   int // 0 = any 2xx
	bodyRe         *regexp.Regexp
	certExpiryWarn time.Duration
	cacheBust      bool        // timing measurements only (see Timing)
	insecure       bool        // no certificate check at all: chain, name, expiry
	timingTLS      *tls.Config // tests only: trust a test server's certificate in Timing
	client         *http.Client
	warn           string // condition observed by the last Check (Warner)
}

// Warning implements Warner: a passing check may still carry a condition
// worth surfacing (certificate nearing expiry).
func (c *httpCheck) Warning() string { return c.warn }

func newHTTPCheck(m config.Monitor) (*httpCheck, error) {
	c := &httpCheck{
		url:            m.URL,
		method:         m.Method,
		headers:        m.Headers,
		expectStatus:   m.ExpectStatus,
		certExpiryWarn: m.CertExpiryWarn.D(),
		cacheBust:      m.CacheBust,
		insecure:       m.Insecure,
		client:         &http.Client{},
	}
	if m.Insecure {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		c.client.Transport = tr
	}
	if m.BodyRegex != "" {
		re, err := regexp.Compile(m.BodyRegex)
		if err != nil {
			return nil, fmt.Errorf("body_regex: %w", err)
		}
		c.bodyRe = re
	}
	return c, nil
}

func (c *httpCheck) Check(ctx context.Context) (bool, string) {
	c.warn = ""
	req, err := http.NewRequestWithContext(ctx, c.method, c.url, nil)
	if err != nil {
		return false, err.Error()
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()

	if c.expectStatus != 0 {
		if resp.StatusCode != c.expectStatus {
			return false, fmt.Sprintf("status %d, expected %d", resp.StatusCode, c.expectStatus)
		}
	} else if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false, fmt.Sprintf("status %d, expected 2xx", resp.StatusCode)
	}

	if c.bodyRe != nil {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		if err != nil {
			return false, fmt.Sprintf("reading body: %v", err)
		}
		if !c.bodyRe.Match(body) {
			return false, fmt.Sprintf("body does not match %q", c.bodyRe.String())
		}
	}

	// Chain validity is already enforced by the TLS handshake; here an expired
	// certificate (reachable with relaxed verification) fails, while one
	// merely approaching expiry only warns — the service is up.
	// An insecure probe asked not to look at the certificate: expiry included.
	if resp.TLS != nil && !c.insecure {
		fail, warn := certExpiry(resp.TLS.PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			return false, fail
		}
		c.warn = warn
	}
	return true, ""
}

func formatDays(d time.Duration) string {
	if d < 0 {
		return "the past — already expired"
	}
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return d.Round(time.Minute).String()
}
