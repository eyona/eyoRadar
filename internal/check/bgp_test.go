package check

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// bgpExporter serves a minimal FRR-style /metrics with a peer state gauge.
func bgpExporter(t *testing.T, state int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "# TYPE frr_bgp_peer_state gauge\n")
		fmt.Fprintf(w, "frr_bgp_peer_state{peer=\"10.0.0.2\"} %d\n", state)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func bgpExporterMonitor(url string, localAS, peerAS int) config.Monitor {
	return config.Monitor{
		Name: "peer", Type: "bgp", Mode: "exporter", SourceURL: url,
		Metric: "frr_bgp_peer_state", Labels: map[string]string{"peer": "10.0.0.2"},
		ExpectState: "Established", Peer: "10.0.0.2", LocalAS: localAS, PeerAS: peerAS,
		Timeout: config.Duration(3 * time.Second),
	}
}

func TestBGPExporterEstablished(t *testing.T) {
	srv := bgpExporter(t, 6) // Established
	c, err := newBGPCheck(bgpExporterMonitor(srv.URL, 65000, 65001))
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestBGPExporterNotEstablished(t *testing.T) {
	srv := bgpExporter(t, 3) // Active
	c, _ := newBGPCheck(bgpExporterMonitor(srv.URL, 65000, 65001))
	ok, msg := c.Check(context.Background())
	if ok {
		t.Fatal("expected failure for Active state")
	}
	// eBGP classification (local != peer AS) and expected-state note in message.
	if !strings.Contains(msg, "eBGP") || !strings.Contains(msg, "Established") {
		t.Errorf("message not diagnostic: %q", msg)
	}
}

func TestBGPClassifiesIBGP(t *testing.T) {
	srv := bgpExporter(t, 3)
	c, _ := newBGPCheck(bgpExporterMonitor(srv.URL, 65000, 65000)) // same AS = iBGP
	_, msg := c.Check(context.Background())
	if !strings.Contains(msg, "iBGP") {
		t.Errorf("expected iBGP classification, got %q", msg)
	}
}

func TestBGPBadState(t *testing.T) {
	m := bgpExporterMonitor("http://x", 1, 2)
	m.ExpectState = "Bogus"
	if _, err := newBGPCheck(m); err == nil {
		t.Fatal("expected error for bad expect_state")
	}
}

func TestBGPActiveReachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)

	// Active mode dials host:179; point it at the fake listener by overriding addr.
	m := config.Monitor{Name: "p", Type: "bgp", Mode: "active", Host: "127.0.0.1", Timeout: config.Duration(time.Second)}
	c, _ := newBGPCheck(m)
	c.addr = addr.String() // redirect to the test listener instead of :179
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected reachable, got %q", msg)
	}

	// A closed port is unreachable.
	c.addr = "127.0.0.1:1"
	if ok, _ := c.Check(context.Background()); ok {
		t.Error("expected unreachable")
	}
}
