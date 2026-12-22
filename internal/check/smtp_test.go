package check

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// smtpServerOpts tunes the fake server's behaviour per test.
type smtpServerOpts struct {
	banner     string      // full greeting line (no CRLF); default a 220 line
	starttls   bool        // advertise and honour STARTTLS
	rejectEHLO bool        // answer EHLO with a 500
	implicit   bool        // wrap the accepted conn in TLS at once (SMTPS)
	tlsConfig  *tls.Config // cert for STARTTLS upgrade / implicit TLS
}

// fakeSMTP starts a local SMTP server that speaks just enough of the dialogue
// (greeting, multiline EHLO, optional STARTTLS, QUIT) for the probe. No
// external network is touched.
func fakeSMTP(t *testing.T, opts smtpServerOpts) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	banner := opts.banner
	if banner == "" {
		banner = "220 mail.test ESMTP ready"
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeSMTP(conn, opts, banner)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func serveFakeSMTP(conn net.Conn, opts smtpServerOpts, banner string) {
	defer conn.Close()
	if opts.implicit {
		tc := tls.Server(conn, opts.tlsConfig)
		if err := tc.Handshake(); err != nil {
			return
		}
		conn = tc
	}
	fmt.Fprintf(conn, "%s\r\n", banner)
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch cmd := strings.TrimRight(line, "\r\n"); {
		case strings.HasPrefix(cmd, "EHLO"):
			switch {
			case opts.rejectEHLO:
				io.WriteString(conn, "500 command not recognized\r\n")
			case opts.starttls:
				io.WriteString(conn, "250-mail.test\r\n250-STARTTLS\r\n250 OK\r\n")
			default:
				io.WriteString(conn, "250-mail.test\r\n250 OK\r\n")
			}
		case cmd == "STARTTLS":
			if !opts.starttls {
				io.WriteString(conn, "500 not supported\r\n")
				continue
			}
			io.WriteString(conn, "220 go ahead\r\n")
			tc := tls.Server(conn, opts.tlsConfig)
			if err := tc.Handshake(); err != nil {
				return
			}
			conn = tc
			r = bufio.NewReader(conn)
		case cmd == "QUIT":
			io.WriteString(conn, "221 bye\r\n")
			return
		default:
			io.WriteString(conn, "500 unknown\r\n")
		}
	}
}

// selfSignedTLS builds a TLS config for the fake server with a freshly minted
// self-signed cert valid for 127.0.0.1 until notAfter.
func selfSignedTLS(t *testing.T, notAfter time.Time) *tls.Config {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}}}
}

func smtpMonitor(host string, port int) config.Monitor {
	return config.Monitor{
		Name: "t", Type: "smtp", Host: host, Port: port,
		Timeout: config.Duration(3 * time.Second),
	}
}

func TestSMTPCheck(t *testing.T) {
	host, port := fakeSMTP(t, smtpServerOpts{})

	t.Run("plain success", func(t *testing.T) {
		c, _ := newSMTPCheck(smtpMonitor(host, port))
		if ok, msg := c.Check(context.Background()); !ok {
			t.Errorf("expected ok, got %q", msg)
		}
	})

	t.Run("banner regex match", func(t *testing.T) {
		m := smtpMonitor(host, port)
		m.ExpectBanner = `ESMTP`
		c, err := newSMTPCheck(m)
		if err != nil {
			t.Fatal(err)
		}
		if ok, msg := c.Check(context.Background()); !ok {
			t.Errorf("expected ok, got %q", msg)
		}
	})

	t.Run("banner regex mismatch", func(t *testing.T) {
		m := smtpMonitor(host, port)
		m.ExpectBanner = `Postfix`
		c, err := newSMTPCheck(m)
		if err != nil {
			t.Fatal(err)
		}
		ok, msg := c.Check(context.Background())
		if ok || !strings.Contains(msg, "does not match") {
			t.Errorf("got ok=%v msg=%q", ok, msg)
		}
	})

	t.Run("bad banner regex is a config error", func(t *testing.T) {
		m := smtpMonitor(host, port)
		m.ExpectBanner = `(`
		if _, err := newSMTPCheck(m); err == nil {
			t.Error("expected compile error for bad regex")
		}
	})
}

func TestSMTPCheckBadGreeting(t *testing.T) {
	host, port := fakeSMTP(t, smtpServerOpts{banner: "554 no service here"})
	c, _ := newSMTPCheck(smtpMonitor(host, port))
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "unexpected greeting") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestSMTPCheckEHLORejected(t *testing.T) {
	host, port := fakeSMTP(t, smtpServerOpts{rejectEHLO: true})
	c, _ := newSMTPCheck(smtpMonitor(host, port))
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "EHLO") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestSMTPCheckDown(t *testing.T) {
	c, _ := newSMTPCheck(smtpMonitor("127.0.0.1", 1))
	if ok, _ := c.Check(context.Background()); ok {
		t.Error("expected connection failure")
	}
}

func TestSMTPDefaultPort(t *testing.T) {
	cases := []struct {
		name string
		m    config.Monitor
		want int
	}{
		{"plain", config.Monitor{Host: "h"}, 25},
		{"smtps", config.Monitor{Host: "h", SMTPS: true}, 465},
		{"starttls", config.Monitor{Host: "h", StartTLS: true}, 587},
		{"explicit wins", config.Monitor{Host: "h", SMTPS: true, Port: 2525}, 2525},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newSMTPCheck(tc.m)
			want := "h:" + strconv.Itoa(tc.want)
			if c.addr != want {
				t.Errorf("addr = %q, want %q", c.addr, want)
			}
		})
	}
}

// The probe always verifies the server chain (no InsecureSkipVerify hook), so a
// self-signed fake cert cannot yield a *verified* handshake in a hermetic test.
// These cases instead prove the STARTTLS/SMTPS negotiation runs and the TLS
// handshake is attempted — it fails on our untrusted cert, which is expected.

func TestSMTPCheckStartTLS(t *testing.T) {
	tlsCfg := selfSignedTLS(t, time.Now().Add(365*24*time.Hour))
	host, port := fakeSMTP(t, smtpServerOpts{starttls: true, tlsConfig: tlsCfg})
	m := smtpMonitor(host, port)
	m.StartTLS = true
	c, _ := newSMTPCheck(m)
	ok, msg := c.Check(context.Background())
	// STARTTLS 220 was accepted (else msg would mention "STARTTLS"); the failure
	// is the untrusted handshake, confirming the upgrade path executed.
	if ok || !strings.Contains(msg, "handshake") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestSMTPCheckStartTLSUnsupported(t *testing.T) {
	// Server does not honour STARTTLS; the probe must report the rejected step.
	host, port := fakeSMTP(t, smtpServerOpts{starttls: false})
	m := smtpMonitor(host, port)
	m.StartTLS = true
	c, _ := newSMTPCheck(m)
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "STARTTLS") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestSMTPCheckSMTPS(t *testing.T) {
	tlsCfg := selfSignedTLS(t, time.Now().Add(365*24*time.Hour))
	host, port := fakeSMTP(t, smtpServerOpts{implicit: true, tlsConfig: tlsCfg})
	m := smtpMonitor(host, port)
	m.SMTPS = true
	c, _ := newSMTPCheck(m)
	ok, msg := c.Check(context.Background())
	// Implicit TLS dial fails verifying the untrusted cert; this exercises the
	// SMTPS dial path end to end.
	if ok || !strings.Contains(msg, "certificate") {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}
