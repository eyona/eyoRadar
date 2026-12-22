package check

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"eyoradar/internal/config"

	"github.com/gorilla/websocket"
)

// wsCloseWait bounds the wait for the server's close acknowledgement. The
// check has already passed by then: a server slow to echo the close frame is
// not a failure, it only means the TCP connection is torn down without it.
const wsCloseWait = 2 * time.Second

// wsHandshakeHeaders are set by the websocket client itself; a configured copy
// is dropped rather than rejected, so a probe switched from `type: http` (which
// had to forge them) keeps working unchanged.
var wsHandshakeHeaders = []string{
	"Upgrade", "Connection", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions",
}

// wsCheck speaks the websocket protocol end to end: a full
// handshake whose Sec-WebSocket-Accept is verified, a ping answered by a pong,
// then a clean close (1000). An http probe forging the upgrade headers only
// sees the 101 and then drops the TCP connection, which the server logs as an
// abnormal closure (1006) on every check — and misses a proxy that relays the
// upgrade while the backend never speaks the protocol.
type wsCheck struct {
	url            string
	headers        http.Header
	certExpiryWarn time.Duration
	dialer         *websocket.Dialer
	warn           string // condition observed by the last Check (Warner)
}

// Warning implements Warner (certificate nearing expiry on wss).
func (c *wsCheck) Warning() string { return c.warn }

func newWSCheck(m config.Monitor) (*wsCheck, error) {
	u, err := config.WebSocketURL(m.URL)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	for k, v := range m.Headers {
		h.Set(k, v)
	}
	for _, k := range wsHandshakeHeaders {
		h.Del(k)
	}
	return &wsCheck{
		url:            u,
		headers:        h,
		certExpiryWarn: m.CertExpiryWarn.D(),
		dialer:         &websocket.Dialer{Proxy: http.ProxyFromEnvironment},
	}, nil
}

func (c *wsCheck) Check(ctx context.Context) (bool, string) {
	c.warn = ""
	conn, resp, err := c.dialer.DialContext(ctx, c.url, c.headers)
	if err != nil {
		if errors.Is(err, websocket.ErrBadHandshake) && resp != nil {
			if resp.StatusCode != http.StatusSwitchingProtocols {
				return false, fmt.Sprintf("status %d, expected 101", resp.StatusCode)
			}
			return false, "invalid handshake response (Upgrade, Connection or Sec-WebSocket-Accept)"
		}
		return false, err.Error()
	}
	defer conn.Close() // also ends the reader below
	// The handshake honored ctx; the frames below go through the raw
	// connection, so bind them to it too.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetReadDeadline(dl)
		conn.SetWriteDeadline(dl)
	}

	// Control frames are handled inside ReadMessage, which only returns on a
	// data message or an error — so a dedicated reader drives the connection,
	// and the pong and the close echo are observed through channels.
	payload := "eyoradar"
	pong := make(chan struct{}, 1)
	conn.SetPongHandler(func(data string) error {
		if data == payload {
			select {
			case pong <- struct{}{}:
			default:
			}
		}
		return nil
	})
	readErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				readErr <- err // the echoed close (a *CloseError), or a failure
				return
			}
		}
	}()

	if tc, ok := conn.NetConn().(*tls.Conn); ok {
		fail, warn := certExpiry(tc.ConnectionState().PeerCertificates, c.certExpiryWarn)
		if fail != "" {
			closeNormally(ctx, conn, readErr)
			return false, fail
		}
		c.warn = warn
	}

	// A server that accepted the upgrade but does not speak the protocol (a
	// proxy relaying to a dead backend) never answers the ping. Data messages
	// it pushes meanwhile (a greeting) are ignored by the reader.
	dl, _ := ctx.Deadline()
	if err := conn.WriteControl(websocket.PingMessage, []byte(payload), dl); err != nil {
		c.warn = ""
		return false, fmt.Sprintf("sending ping: %v", err)
	}
	select {
	case <-pong:
	case err := <-readErr:
		c.warn = ""
		var ne net.Error
		if ctx.Err() != nil || (errors.As(err, &ne) && ne.Timeout()) {
			return false, "no pong before timeout"
		}
		return false, fmt.Sprintf("waiting for pong: %v", err)
	case <-ctx.Done():
		c.warn = ""
		return false, "no pong before timeout"
	}
	closeNormally(ctx, conn, readErr)
	return true, ""
}

// closeNormally sends a normal-closure frame (1000) and waits briefly for the
// server's echo, so the server records a clean close instead of an abnormal
// one (1006). The check's verdict is already known: a late echo is not a
// failure, the connection is then simply torn down.
func closeNormally(ctx context.Context, conn *websocket.Conn, readErr <-chan error) {
	msg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
	if err := conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(wsCloseWait)); err != nil {
		return
	}
	select {
	case <-readErr:
	case <-time.After(wsCloseWait):
	case <-ctx.Done():
	}
}
