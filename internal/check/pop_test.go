package check

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
)

// fakePOP answers a minimal POP3 conversation. The mailbox password "good"
// authenticates; anything else yields -ERR to PASS.
func fakePOP(t *testing.T) (host string, port int) {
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
				c.Write([]byte("+OK POP3 ready\r\n"))
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch cmd := strings.TrimSpace(line); {
					case strings.HasPrefix(cmd, "USER "):
						c.Write([]byte("+OK\r\n"))
					case strings.HasPrefix(cmd, "PASS "):
						if strings.TrimPrefix(cmd, "PASS ") == "good" {
							c.Write([]byte("+OK\r\n"))
						} else {
							c.Write([]byte("-ERR auth failed\r\n"))
						}
					case cmd == "STAT":
						c.Write([]byte("+OK 0 0\r\n"))
					case cmd == "QUIT":
						c.Write([]byte("+OK bye\r\n"))
						return
					default:
						c.Write([]byte("-ERR unknown command\r\n"))
					}
				}
			}(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func popMonitor(host string, port int) config.Monitor {
	return config.Monitor{
		Name: "t", Type: "pop", Host: host, Port: port,
		Timeout: config.Duration(3 * time.Second),
	}
}

func popContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestPOPCheckBanner(t *testing.T) {
	host, port := fakePOP(t)
	c, _ := newPOPCheck(popMonitor(host, port))
	if ok, msg := c.Check(popContext(t)); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestPOPCheckAuth(t *testing.T) {
	host, port := fakePOP(t)
	m := popMonitor(host, port)
	m.Username = "alice"
	m.Password = "good"
	c, _ := newPOPCheck(m)
	if ok, msg := c.Check(popContext(t)); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestPOPCheckWrongAuth(t *testing.T) {
	host, port := fakePOP(t)
	m := popMonitor(host, port)
	m.Username = "alice"
	m.Password = "bad"
	c, _ := newPOPCheck(m)
	ok, msg := c.Check(popContext(t))
	if ok || !(strings.Contains(msg, "auth") || strings.Contains(msg, "-ERR")) {
		t.Errorf("got ok=%v msg=%q", ok, msg)
	}
}

func TestPOPCheckDown(t *testing.T) {
	c, _ := newPOPCheck(popMonitor("127.0.0.1", 1))
	if ok, _ := c.Check(popContext(t)); ok {
		t.Error("expected connection failure")
	}
}

func TestPOPDefaultPort(t *testing.T) {
	plain, _ := newPOPCheck(config.Monitor{Host: "h"})
	if plain.addr != "h:110" {
		t.Errorf("plain addr = %q", plain.addr)
	}
	secure, _ := newPOPCheck(config.Monitor{Host: "h", TLS: true})
	if secure.addr != "h:995" {
		t.Errorf("tls addr = %q", secure.addr)
	}
}
