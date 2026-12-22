package check

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// A realistic OPNsense get_vip_status payload (trimmed).
const carpSampleMaster = `{
  "rows": [
    {"interface":"wan","vhid":"1@em0","mode":"carp","status":"MASTER","status_txt":"MASTER"},
    {"interface":"lan","vhid":"2@em1","mode":"carp","status":"MASTER","status_txt":"MASTER"}
  ],
  "rowCount": 2, "total": 2, "current": 1
}`

const carpSampleInit = `{
  "rows": [
    {"interface":"wan","vhid":"1@em0","mode":"carp","status":"MASTER"},
    {"interface":"lan","vhid":"2@em1","mode":"carp","status":"INIT"}
  ]
}`

func carpServer(t *testing.T, key, secret, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != key || p != secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/diagnostics/interface/get_vip_status" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func carpMonitor(url, key, secret, expect string, vhid int) config.Monitor {
	return config.Monitor{
		Name: "fw", Type: "carp", URL: url, APIKey: key, APISecret: secret,
		ExpectState: expect, VHID: vhid, Timeout: config.Duration(3 * time.Second),
	}
}

func TestCARPAnyConsistent(t *testing.T) {
	srv := carpServer(t, "k", "s", carpSampleMaster)
	c, _ := newCARPCheck(carpMonitor(srv.URL, "k", "s", "any-consistent", 0))
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestCARPInitFails(t *testing.T) {
	srv := carpServer(t, "k", "s", carpSampleInit)
	c, _ := newCARPCheck(carpMonitor(srv.URL, "k", "s", "any-consistent", 0))
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "INIT") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestCARPExpectMaster(t *testing.T) {
	srv := carpServer(t, "k", "s", carpSampleMaster)
	c, _ := newCARPCheck(carpMonitor(srv.URL, "k", "s", "MASTER", 0))
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
	// Expecting BACKUP should fail (both are MASTER).
	c, _ = newCARPCheck(carpMonitor(srv.URL, "k", "s", "BACKUP", 0))
	if ok, msg := c.Check(context.Background()); ok || !strings.Contains(msg, "expected all BACKUP") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestCARPFilterVHID(t *testing.T) {
	srv := carpServer(t, "k", "s", carpSampleInit)
	// Only watch VHID 1 (MASTER) → healthy despite VHID 2 being INIT.
	c, _ := newCARPCheck(carpMonitor(srv.URL, "k", "s", "any-consistent", 1))
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok watching VHID 1, got %q", msg)
	}
	// A missing VHID is a diagnostic error.
	c, _ = newCARPCheck(carpMonitor(srv.URL, "k", "s", "any-consistent", 9))
	if ok, msg := c.Check(context.Background()); ok || !strings.Contains(msg, "VHID 9") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestCARPBadAuth(t *testing.T) {
	srv := carpServer(t, "k", "s", carpSampleMaster)
	c, _ := newCARPCheck(carpMonitor(srv.URL, "k", "wrong", "any-consistent", 0))
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "api_key/api_secret") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}
