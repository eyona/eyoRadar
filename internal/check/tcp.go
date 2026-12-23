package check

import (
	"context"
	"net"
	"strconv"

	"eyoradar/internal/config"
)

// tcpCheck passes when a TCP port accepts a connection. Nothing is sent or
// read: it says that something listens there and is reachable, not that the
// service behind it answers properly — a protocol probe (http, smtp, redis…)
// says more wherever one exists.
type tcpCheck struct{ addr string }

func newTCPCheck(m config.Monitor) (*tcpCheck, error) {
	return &tcpCheck{addr: net.JoinHostPort(m.Host, strconv.Itoa(m.Port))}, nil
}

func (c *tcpCheck) Check(ctx context.Context) (bool, string) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return false, err.Error()
	}
	conn.Close()
	return true, ""
}
