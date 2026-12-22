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

// imapCheck speaks just enough of the IMAP4rev1 line protocol to confirm a
// server is alive: greeting, CAPABILITY, and (with credentials) LOGIN/LOGOUT.
// No client library — the dialogue is a handful of CRLF-terminated lines, like
// the redis probe. With TLS it also warns ahead of certificate expiry.
type imapCheck struct {
	host           string
	addr           string
	tls            bool
	username       string
	password       string
	certExpiryWarn time.Duration
	warn           string // condition observed by the last Check (Warner)
}

// Warning implements Warner (certificate nearing expiry on a passing check).
func (c *imapCheck) Warning() string { return c.warn }

func newIMAPCheck(m config.Monitor) (*imapCheck, error) {
	port := m.Port
	if port == 0 {
		if m.TLS {
			port = 993
		} else {
			port = 143
		}
	}
	return &imapCheck{
		host:           m.Host,
		addr:           net.JoinHostPort(m.Host, strconv.Itoa(port)),
		tls:            m.TLS,
		username:       m.Username,
		password:       m.Password,
		certExpiryWarn: m.CertExpiryWarn.D(),
	}, nil
}

func (c *imapCheck) Check(ctx context.Context) (bool, string) {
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
		fail, warn := certExpiry(tconn.ConnectionState().PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			return false, fail
		}
		c.warn = warn
	}

	r := bufio.NewReader(conn)

	// Greeting.
	line, err := r.ReadString('\n')
	if err != nil {
		return false, fmt.Sprintf("reading greeting: %v", err)
	}
	if greeting := strings.TrimSpace(line); !strings.HasPrefix(greeting, "* OK") {
		return false, fmt.Sprintf("unexpected greeting %q", greeting)
	}

	if err := imapCommand(conn, r, "a1", "CAPABILITY"); err != nil {
		return false, err.Error()
	}

	if c.username != "" && c.password != "" {
		login := fmt.Sprintf("LOGIN %s %s", imapQuote(c.username), imapQuote(c.password))
		if err := imapCommand(conn, r, "a2", login); err != nil {
			return false, fmt.Sprintf("login: %v", err)
		}
		// LOGOUT is courtesy; a server hanging up after it is fine.
		imapCommand(conn, r, "a3", "LOGOUT")
	} else {
		imapCommand(conn, r, "a2", "LOGOUT")
	}

	return true, ""
}

// imapCommand sends "<tag> <cmd>\r\n" and reads until the tagged completion,
// skipping untagged ("* ...") responses. It fails on a NO/BAD completion or any
// completion that is not OK.
func imapCommand(conn net.Conn, r *bufio.Reader, tag, cmd string) error {
	if _, err := fmt.Fprintf(conn, "%s %s\r\n", tag, cmd); err != nil {
		return err
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, tag+" ") {
			continue // untagged / continuation response
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 || fields[1] != "OK" {
			return fmt.Errorf("unexpected reply %q", trimmed)
		}
		return nil
	}
}

// imapQuote wraps a string in an IMAP quoted string, escaping backslashes and
// double quotes.
func imapQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
