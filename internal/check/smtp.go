package check

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/config"
)

// smtpCheck hand-rolls the minimal SMTP dialogue (greeting, EHLO, optional
// STARTTLS/implicit TLS, QUIT) over raw TCP. It avoids net/smtp so it can reach
// the TLS ConnectionState and warn ahead of certificate expiry.
type smtpCheck struct {
	addr           string
	host           string
	startTLS       bool
	smtps          bool
	banner         *regexp.Regexp
	certExpiryWarn time.Duration
	warn           string // condition observed by the last Check (Warner)
}

// Warning implements Warner (certificate nearing expiry on a passing check).
func (c *smtpCheck) Warning() string { return c.warn }

func newSMTPCheck(m config.Monitor) (*smtpCheck, error) {
	port := m.Port
	if port == 0 {
		switch {
		case m.SMTPS:
			port = 465
		case m.StartTLS:
			port = 587
		default:
			port = 25
		}
	}
	c := &smtpCheck{
		addr:           net.JoinHostPort(m.Host, strconv.Itoa(port)),
		host:           m.Host,
		startTLS:       m.StartTLS,
		smtps:          m.SMTPS,
		certExpiryWarn: m.CertExpiryWarn.D(),
	}
	if m.ExpectBanner != "" {
		re, err := regexp.Compile(m.ExpectBanner)
		if err != nil {
			return nil, fmt.Errorf("expect_banner: %w", err)
		}
		c.banner = re
	}
	return c, nil
}

func (c *smtpCheck) Check(ctx context.Context) (bool, string) {
	c.warn = ""
	var deadline time.Time
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}

	// SMTPS wraps the socket in TLS from the first byte; plain and STARTTLS
	// start in the clear.
	var conn net.Conn
	if c.smtps {
		d := &net.Dialer{Deadline: deadline}
		tc, err := tls.DialWithDialer(d, "tcp", c.addr, &tls.Config{ServerName: c.host})
		if err != nil {
			return false, err.Error()
		}
		conn = tc
	} else {
		var d net.Dialer
		nc, err := d.DialContext(ctx, "tcp", c.addr)
		if err != nil {
			return false, err.Error()
		}
		conn = nc
	}
	defer conn.Close()
	if !deadline.IsZero() {
		conn.SetDeadline(deadline)
	}
	r := bufio.NewReader(conn)

	// Greeting: must be a 220 line, optionally matched against ExpectBanner.
	line, err := smtpReadReply(r)
	if err != nil {
		return false, fmt.Sprintf("reading greeting: %v", err)
	}
	if !strings.HasPrefix(line, "220") {
		return false, fmt.Sprintf("unexpected greeting: %q", line)
	}
	if c.banner != nil && !c.banner.MatchString(line) {
		return false, fmt.Sprintf("banner %q does not match %q", line, c.banner.String())
	}

	if err := smtpCmd(conn, r, "EHLO eyoradar", "250"); err != nil {
		return false, fmt.Sprintf("EHLO: %v", err)
	}

	if c.smtps {
		fail, warn := certExpiry(conn.(*tls.Conn).ConnectionState().PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			return false, fail
		}
		c.warn = warn
	}

	if c.startTLS && !c.smtps {
		if err := smtpCmd(conn, r, "STARTTLS", "220"); err != nil {
			return false, fmt.Sprintf("STARTTLS: %v", err)
		}
		tc := tls.Client(conn, &tls.Config{ServerName: c.host})
		if err := tc.HandshakeContext(ctx); err != nil {
			return false, fmt.Sprintf("TLS handshake: %v", err)
		}
		conn = tc
		if !deadline.IsZero() {
			conn.SetDeadline(deadline)
		}
		r = bufio.NewReader(conn)
		if err := smtpCmd(conn, r, "EHLO eyoradar", "250"); err != nil {
			return false, fmt.Sprintf("EHLO after STARTTLS: %v", err)
		}
		fail, warn := certExpiry(tc.ConnectionState().PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			return false, fail
		}
		c.warn = warn
	}

	// A polite QUIT should draw a 221, but a server that just drops the
	// connection at this point is not a failure.
	if err := smtpCmd(conn, r, "QUIT", "221"); err != nil {
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return false, fmt.Sprintf("QUIT: %v", err)
		}
	}
	return true, ""
}

// smtpCmd writes cmd and verifies the final reply line starts with wantCode.
func smtpCmd(conn net.Conn, r *bufio.Reader, cmd, wantCode string) error {
	if _, err := fmt.Fprintf(conn, "%s\r\n", cmd); err != nil {
		return err
	}
	line, err := smtpReadReply(r)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, wantCode) {
		return fmt.Errorf("server said %q, wanted %s", line, wantCode)
	}
	return nil
}

// smtpReadReply reads one (possibly multiline) SMTP reply, consuming
// continuation lines whose 4th byte is '-' ("250-..."), and returns the final
// line whose 4th byte is a space ("250 ...").
func smtpReadReply(r *bufio.Reader) (string, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if len(line) >= 4 && line[3] == '-' {
			continue
		}
		return line, nil
	}
}
