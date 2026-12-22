package check

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"eyoradar/internal/config"
)

// bgpFSM maps BGP finite-state-machine names to the numeric value exported by
// FRR / Quagga / BIRD2 as *_bgp_peer_state gauges (Established = 6).
var bgpFSM = map[string]int{
	"idle": 1, "connect": 2, "active": 3,
	"opensent": 4, "openconfirm": 5, "established": 6,
}

// bgpCheck verifies a BGP session. In the default "exporter" mode it reuses the
// Prometheus probe against a routing daemon's metrics endpoint, asserting the
// peer's state gauge equals the expected FSM value. In "active" mode it performs
// a minimal TCP:179 reachability probe only — it does NOT speak BGP.
type bgpCheck struct {
	mode string

	// exporter mode
	prom   *promCheck
	expect string

	// active mode
	addr string

	// classification (both modes)
	peer            string
	localAS, peerAS int
}

func newBGPCheck(m config.Monitor) (*bgpCheck, error) {
	c := &bgpCheck{
		mode: m.Mode, peer: m.Peer, localAS: m.LocalAS, peerAS: m.PeerAS,
		expect: m.ExpectState,
	}
	switch m.Mode {
	case "exporter":
		want, err := bgpStateValue(m.ExpectState)
		if err != nil {
			return nil, err
		}
		// Reuse the Prometheus probe: same URL/metric/labels, with a rule that
		// asserts the state gauge equals the expected FSM value.
		pm := m
		pm.URL = m.SourceURL
		pm.Rule = "== " + strconv.Itoa(want)
		prom, err := newPromCheck(pm)
		if err != nil {
			return nil, err
		}
		c.prom = prom
	case "active":
		target := m.Host
		if target == "" {
			target = m.Peer
		}
		if target == "" {
			return nil, fmt.Errorf("active mode needs host (or peer)")
		}
		c.addr = net.JoinHostPort(target, "179")
	default:
		return nil, fmt.Errorf("unknown bgp mode %q", m.Mode)
	}
	return c, nil
}

func (c *bgpCheck) Check(ctx context.Context) (bool, string) {
	switch c.mode {
	case "active":
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", c.addr)
		if err != nil {
			return false, fmt.Sprintf("%s: TCP 179 unreachable: %v", c.label(), err)
		}
		conn.Close()
		return true, ""
	default: // exporter
		ok, msg := c.prom.Check(ctx)
		if ok {
			return true, ""
		}
		return false, fmt.Sprintf("%s expected %s: %s", c.label(), c.expect, msg)
	}
}

// label describes the session for diagnostics, e.g.
// "iBGP peer 10.0.0.2 (AS65000)" or "eBGP peer 10.0.0.2 (AS65001)".
func (c *bgpCheck) label() string {
	kind := "BGP"
	if c.localAS != 0 && c.peerAS != 0 {
		if c.localAS == c.peerAS {
			kind = "iBGP"
		} else {
			kind = "eBGP"
		}
	}
	var b strings.Builder
	b.WriteString(kind)
	if c.peer != "" {
		fmt.Fprintf(&b, " peer %s", c.peer)
	}
	if c.peerAS != 0 {
		fmt.Fprintf(&b, " (AS%d)", c.peerAS)
	}
	return b.String()
}

// bgpStateValue resolves an expect_state to its numeric FSM value: an FSM name
// (case-insensitive) or an explicit integer.
func bgpStateValue(s string) (int, error) {
	if n, ok := bgpFSM[strings.ToLower(strings.TrimSpace(s))]; ok {
		return n, nil
	}
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n, nil
	}
	return 0, fmt.Errorf("expect_state %q: not a BGP state name (Idle/Connect/Active/OpenSent/OpenConfirm/Established) or a number", s)
}
