package check

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// fakeIMAP answers a minimal IMAP4rev1 dialogue: greeting, CAPABILITY, LOGIN
// (accepting only user/pass), and LOGOUT. It reads the client's real tag from
// each line and echoes it in the tagged completion, like a real server.
func fakeIMAP(t *testing.T, user, pass string) (host string, port int) {
	t.Helper()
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
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				fmt.Fprint(c, "* OK IMAP4rev1 ready\r\n")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					fields := strings.Fields(strings.TrimSpace(line))
					if len(fields) < 2 {
						continue
					}
					tag, cmd := fields[0], strings.ToUpper(fields[1])
					switch cmd {
					case "CAPABILITY":
						fmt.Fprint(c, "* CAPABILITY IMAP4rev1 AUTH=PLAIN\r\n")
						fmt.Fprintf(c, "%s OK CAPABILITY completed\r\n", tag)
					case "LOGIN":
						gotUser := imapUnquote(fields[2])
						gotPass := imapUnquote(fields[3])
						if gotUser == user && gotPass == pass {
							fmt.Fprintf(c, "%s OK LOGIN completed\r\n", tag)
						} else {
							fmt.Fprintf(c, "%s NO invalid credentials\r\n", tag)
						}
					case "LOGOUT":
						fmt.Fprint(c, "* BYE logging out\r\n")
						fmt.Fprintf(c, "%s OK LOGOUT completed\r\n", tag)
						return
					default:
						fmt.Fprintf(c, "%s BAD unknown command\r\n", tag)
					}
				}
			}(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

// imapUnquote strips the surrounding quotes and unescapes an IMAP quoted string.
func imapUnquote(s string) string {
	s = strings.TrimPrefix(s, `"`)
	s = strings.TrimSuffix(s, `"`)
	s = strings.ReplaceAll(s, `\"`, `"`)
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s
}

func imapMonitor(host string, port int) config.Monitor {
	return config.Monitor{
		Name: "t", Type: "imap", Host: host, Port: port,
		Timeout: config.Duration(3 * time.Second),
	}
}

func TestIMAPCheckNoCreds(t *testing.T) {
	host, port := fakeIMAP(t, "", "")
	c, _ := newIMAPCheck(imapMonitor(host, port))
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestIMAPCheckCreds(t *testing.T) {
	host, port := fakeIMAP(t, "alice", "s3cret")
	m := imapMonitor(host, port)
	m.Username, m.Password = "alice", "s3cret"
	c, _ := newIMAPCheck(m)
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestIMAPCheckBadCreds(t *testing.T) {
	host, port := fakeIMAP(t, "alice", "s3cret")
	m := imapMonitor(host, port)
	m.Username, m.Password = "alice", "wrong"
	c, _ := newIMAPCheck(m)
	ok, msg := c.Check(context.Background())
	if ok {
		t.Fatal("expected auth failure, got ok")
	}
	low := strings.ToLower(msg)
	if !strings.Contains(low, "login") && !strings.Contains(low, "no") && !strings.Contains(low, "bad") {
		t.Errorf("message should mention the auth failure, got %q", msg)
	}
}

func TestIMAPCheckDown(t *testing.T) {
	c, _ := newIMAPCheck(imapMonitor("127.0.0.1", 1))
	if ok, _ := c.Check(context.Background()); ok {
		t.Error("expected connection failure")
	}
}

func TestIMAPDefaultPort(t *testing.T) {
	plain, _ := newIMAPCheck(config.Monitor{Host: "h"})
	if plain.addr != "h:"+strconv.Itoa(143) {
		t.Errorf("plain addr = %q, want h:143", plain.addr)
	}
	secure, _ := newIMAPCheck(config.Monitor{Host: "h", TLS: true})
	if secure.addr != "h:"+strconv.Itoa(993) {
		t.Errorf("tls addr = %q, want h:993", secure.addr)
	}
}
