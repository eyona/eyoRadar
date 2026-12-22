package check

import (
	"context"
	"fmt"
	"time"

	"eyoradar/internal/config"

	probing "github.com/prometheus-community/pro-bing"
)

type pingCheck struct {
	host       string
	count      int
	privileged bool
	timeout    time.Duration
	lastRTT    time.Duration // measured round-trip of the last Check (see Latency)
	warn       string        // condition observed by the last Check (Warner)
}

func newPingCheck(m config.Monitor) (*pingCheck, error) {
	return &pingCheck{
		host:       m.Host,
		count:      m.Count,
		privileged: m.Privileged,
		timeout:    m.Timeout.D(),
	}, nil
}

func (c *pingCheck) Check(ctx context.Context) (bool, string) {
	c.warn = ""
	pinger, err := probing.NewPinger(c.host)
	if err != nil {
		return false, err.Error()
	}
	pinger.Count = c.count
	pinger.Timeout = c.timeout
	pinger.Interval = 200 * time.Millisecond
	pinger.SetPrivileged(c.privileged)

	if err := pinger.RunWithContext(ctx); err != nil {
		return false, err.Error()
	}
	stats := pinger.Statistics()
	if stats.PacketsRecv == 0 {
		c.lastRTT = 0
		return false, fmt.Sprintf("no reply from %s (%d packets sent)", c.host, stats.PacketsSent)
	}
	c.lastRTT = stats.AvgRtt // the real round-trip, not the wall-clock of N spaced pings
	// Partial loss: the host answers, so the check passes — but as a warning
	// (amber state, notified after the threshold), no longer a silent message.
	if stats.PacketLoss > 0 {
		c.warn = fmt.Sprintf("%.0f%% loss, avg %s", stats.PacketLoss, stats.AvgRtt.Round(time.Millisecond))
	}
	return true, ""
}

// Warning implements Warner: partial packet loss on a passing check.
func (c *pingCheck) Warning() string { return c.warn }

// Latency reports the measured round-trip time, so the recorded latency is the
// ping RTT rather than Check's wall-clock (which includes the interval between
// the count probes — e.g. 2×200 ms for count:3). See check.LatencyReporter.
func (c *pingCheck) Latency() time.Duration { return c.lastRTT }

// SelfTestPing pings 127.0.0.1 once so a missing capability or sysctl fails
// at startup with an actionable message instead of every check failing forever.
func SelfTestPing(privileged bool) error {
	pinger, err := probing.NewPinger("127.0.0.1")
	if err != nil {
		return err
	}
	pinger.Count = 1
	pinger.Timeout = 2 * time.Second
	pinger.SetPrivileged(privileged)
	if err := pinger.Run(); err != nil {
		hint := `sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"   (unprivileged ICMP)`
		if privileged {
			hint = "sudo setcap cap_net_raw+ep ./eyoradar   (or run as root / systemd AmbientCapabilities=CAP_NET_RAW)"
		}
		return fmt.Errorf("ping self-test failed: %v\nfix: %s", err, hint)
	}
	return nil
}
