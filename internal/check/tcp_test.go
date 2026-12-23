package check

import (
	"context"
	"net"
	"testing"
	"time"

	"eyoradar/internal/config"
)

func TestTCPCheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	c, err := New(config.Monitor{Name: "ssh", Type: "tcp", Host: "127.0.0.1", Port: port})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ok, msg := c.Check(ctx); !ok || msg != "" {
		t.Fatalf("open port: ok=%v msg=%q", ok, msg)
	}
	ln.Close()
	if ok, msg := c.Check(ctx); ok || msg == "" {
		t.Fatalf("closed port: ok=%v msg=%q", ok, msg)
	}
}
