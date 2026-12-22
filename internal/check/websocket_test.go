package check

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"

	"github.com/gorilla/websocket"
)

func wsMonitor(url string) config.Monitor {
	return config.Monitor{
		Name: "t", Type: "websocket", URL: url,
		Timeout: config.Duration(5 * time.Second),
	}
}

// wsServer echoes the protocol like a real endpoint: the default handlers
// answer pings and echo the close. greeting, when set, is pushed first. The
// close code the client sent is reported on closed.
func wsServer(greeting string, closed chan<- int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if greeting != "" {
			conn.WriteMessage(websocket.TextMessage, []byte(greeting))
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				code := -1
				var ce *websocket.CloseError
				if errors.As(err, &ce) {
					code = ce.Code
				}
				if closed != nil {
					closed <- code
				}
				return
			}
		}
	}
}

func TestWebSocketCheck(t *testing.T) {
	// The whole point — the server must see a clean close (1000),
	// not the abnormal closure (1006) an http probe leaves behind.
	t.Run("full exchange ends in a clean close", func(t *testing.T) {
		closed := make(chan int, 1)
		srv := httptest.NewServer(wsServer("", closed))
		defer srv.Close()
		c, err := newWSCheck(wsMonitor("ws" + strings.TrimPrefix(srv.URL, "http")))
		if err != nil {
			t.Fatal(err)
		}
		if ok, msg := c.Check(context.Background()); !ok {
			t.Fatalf("expected ok, got %q", msg)
		}
		select {
		case code := <-closed:
			if code != websocket.CloseNormalClosure {
				t.Errorf("server saw close code %d, want 1000", code)
			}
		case <-time.After(3 * time.Second):
			t.Error("server never saw the close")
		}
	})
	// A probe switched from `type: http` keeps its https url and the upgrade
	// headers it had to forge; both must be accepted as is.
	t.Run("http spelling and forged handshake headers", func(t *testing.T) {
		srv := httptest.NewServer(wsServer("", nil))
		defer srv.Close()
		m := wsMonitor(srv.URL)
		m.Headers = map[string]string{
			"Connection": "Upgrade", "Upgrade": "websocket",
			"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Origin": srv.URL, // checked by the Upgrader
		}
		c, err := newWSCheck(m)
		if err != nil {
			t.Fatal(err)
		}
		if ok, msg := c.Check(context.Background()); !ok {
			t.Errorf("expected ok, got %q", msg)
		}
	})
	t.Run("a greeting before the pong is skipped", func(t *testing.T) {
		srv := httptest.NewServer(wsServer(`{"type":"welcome"}`, nil))
		defer srv.Close()
		c, _ := newWSCheck(wsMonitor(srv.URL))
		if ok, msg := c.Check(context.Background()); !ok {
			t.Errorf("expected ok, got %q", msg)
		}
	})
	t.Run("no upgrade fails with the status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("plain page"))
		}))
		defer srv.Close()
		c, _ := newWSCheck(wsMonitor(srv.URL))
		ok, msg := c.Check(context.Background())
		if ok || !strings.Contains(msg, "status 200, expected 101") {
			t.Errorf("got ok=%v msg=%q", ok, msg)
		}
	})
	// What the http probe could not see: a 101 whose Sec-WebSocket-Accept
	// does not answer our key.
	t.Run("wrong Sec-WebSocket-Accept fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, brw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n" +
				"Connection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
			brw.Flush()
			bufio.NewReader(conn).ReadByte() // hold until the client gives up
		}))
		defer srv.Close()
		c, _ := newWSCheck(wsMonitor(srv.URL))
		ok, msg := c.Check(context.Background())
		if ok || !strings.Contains(msg, "invalid handshake") {
			t.Errorf("got ok=%v msg=%q", ok, msg)
		}
	})
	// A proxy that relays the upgrade to a backend that never speaks the
	// protocol: the handshake succeeds, the ping is never answered.
	t.Run("upgraded but silent fails on the pong", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			time.Sleep(time.Second) // never reads, so never answers the ping
		}))
		defer srv.Close()
		c, _ := newWSCheck(wsMonitor(srv.URL))
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		ok, msg := c.Check(ctx)
		if ok || !strings.Contains(msg, "no pong") {
			t.Errorf("got ok=%v msg=%q", ok, msg)
		}
	})
	t.Run("connection refused", func(t *testing.T) {
		c, _ := newWSCheck(wsMonitor("ws://127.0.0.1:1/nope"))
		if ok, _ := c.Check(context.Background()); ok {
			t.Error("expected failure")
		}
	})
}

func TestWebSocketCheckTLSExpiry(t *testing.T) {
	srv := httptest.NewTLSServer(wsServer("", nil))
	defer srv.Close()

	newTLSCheck := func(warn time.Duration) *wsCheck {
		m := wsMonitor(srv.URL) // https:// → wss://
		m.CertExpiryWarn = config.Duration(warn)
		c, err := newWSCheck(m)
		if err != nil {
			t.Fatal(err)
		}
		c.dialer.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		return c
	}

	t.Run("not expiring soon", func(t *testing.T) {
		c := newTLSCheck(time.Hour)
		if ok, msg := c.Check(context.Background()); !ok {
			t.Errorf("expected ok, got %q", msg)
		}
		if w := c.Warning(); w != "" {
			t.Errorf("no warning expected, got %q", w)
		}
	})
	// Same semantics as http: near expiry warns, the check passes.
	t.Run("expiring within window warns, stays up", func(t *testing.T) {
		c := newTLSCheck(100 * 365 * 24 * time.Hour)
		if ok, msg := c.Check(context.Background()); !ok {
			t.Fatalf("a near-expiry certificate must not fail the check: %q", msg)
		}
		if w := c.Warning(); !strings.Contains(w, "TLS certificate expires") {
			t.Errorf("warning = %q, want the expiry condition", w)
		}
	})
}
