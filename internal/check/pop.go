package check

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/config"
)

// popCheck connects to a POP3 server, optionally over implicit TLS (POP3S),
// asserts the +OK greeting, and — when credentials are given — performs a real
// USER/PASS/STAT login. No client library; the protocol is a handful of lines.
type popCheck struct {
	host           string
	addr           string
	tls            bool
	username       string
	password       string
	certExpiryWarn time.Duration
	warn           string // condition observed by the last Check (Warner)
}

// Warning implements Warner (certificate nearing expiry on a passing check).
func (c *popCheck) Warning() string { return c.warn }

func newPOPCheck(m config.Monitor) (*popCheck, error) {
	port := m.Port
	if port == 0 {
		if m.TLS {
			port = 995
		} else {
			port = 110
		}
	}
	return &popCheck{
		host:           m.Host,
		addr:           net.JoinHostPort(m.Host, strconv.Itoa(port)),
		tls:            m.TLS,
		username:       m.Username,
		password:       m.Password,
		certExpiryWarn: m.CertExpiryWarn.D(),
	}, nil
}

func (c *popCheck) Check(ctx context.Context) (bool, string) {
	c.warn = ""
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return false, err.Error()
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}

	if c.tls {
		tconn := tls.Client(conn, &tls.Config{ServerName: c.host})
		if err := tconn.HandshakeContext(ctx); err != nil {
			return false, fmt.Sprintf("tls handshake: %v", err)
		}
		conn = tconn
		if deadline, ok := ctx.Deadline(); ok {
			conn.SetDeadline(deadline)
		}
		fail, warn := certExpiry(tconn.ConnectionState().PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			return false, fail
		}
		c.warn = warn
	}

	r := bufio.NewReader(conn)

	// Greeting must be a positive status indicator.
	line, err := r.ReadString('\n')
	if err != nil {
		return false, fmt.Sprintf("reading greeting: %v", err)
	}
	if line = strings.TrimRight(line, "\r\n"); !strings.HasPrefix(line, "+OK") {
		return false, fmt.Sprintf("unexpected greeting %q", line)
	}

	if c.username != "" && c.password != "" {
		if err := popCommand(conn, r, "USER "+c.username, "+OK"); err != nil {
			return false, fmt.Sprintf("USER: %v", err)
		}
		if err := popCommand(conn, r, "PASS "+c.password, "+OK"); err != nil {
			return false, fmt.Sprintf("auth (PASS): %v", err)
		}
		if err := popCommand(conn, r, "STAT", "+OK"); err != nil {
			return false, fmt.Sprintf("STAT: %v", err)
		}
	}

	// Best-effort QUIT; a closed connection here is tolerated.
	popCommand(conn, r, "QUIT", "+OK")
	return true, ""
}

// popCommand sends cmd and requires the reply line to start with want.
func popCommand(conn net.Conn, r *bufio.Reader, cmd, want string) error {
	if _, err := fmt.Fprintf(conn, "%s\r\n", cmd); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	if line = strings.TrimRight(line, "\r\n"); !strings.HasPrefix(line, want) {
		return fmt.Errorf("unexpected reply %q", line)
	}
	return nil
}
