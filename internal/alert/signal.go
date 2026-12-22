package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Signal sends messages through a signal-cli-rest-api compatible gateway
// (POST {url} with {"message", "number", "recipients"}). Several gateway URLs
// may be given for high availability: they are tried in order until one accepts
// the message, so a dead gateway host never swallows an alert.
type Signal struct {
	URLs       []string // full /v2/send endpoints, primary first
	Number     string   // sender number registered on the gateway
	Recipients []string
	Client     *http.Client
}

func NewSignal(url string, fallbacks []string, number string, recipients []string) *Signal {
	urls := append([]string{url}, fallbacks...)
	return &Signal{URLs: urls, Number: number, Recipients: recipients, Client: &http.Client{}}
}

func (s *Signal) Send(ctx context.Context, title, message string) error {
	return s.send(ctx, title+"\n"+message)
}

// SendAlert lays the alert out as text: a headline, one fact per line, the
// probe's page last.
func (s *Signal) SendAlert(ctx context.Context, a Alert) error {
	return s.send(ctx, a.PlainText())
}

func (s *Signal) send(ctx context.Context, text string) error {
	payload, err := json.Marshal(map[string]any{
		"message":    text,
		"number":     s.Number,
		"recipients": s.Recipients,
	})
	if err != nil {
		return err
	}
	var errs []error
	for i, url := range s.URLs {
		if err := s.post(ctx, url, payload); err != nil {
			errs = append(errs, fmt.Errorf("gateway %d/%d: %w", i+1, len(s.URLs), err))
			continue // failover to the next gateway
		}
		return nil // delivered
	}
	return fmt.Errorf("signal: all %d gateway(s) failed: %w", len(s.URLs), errors.Join(errs...))
}

func (s *Signal) post(ctx context.Context, url string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.Client.Do(req)
	if err != nil {
		return WithoutURL(err) // a gateway URL may hold user:password
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}
