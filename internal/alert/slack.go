package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// slackChannelID matches a Slack conversation ID: public (C), private or
// legacy group (G), direct message (D). A channel *name* such as #ops is
// refused here, because the API rejects it with an obscure channel_not_found.
var slackChannelID = regexp.MustCompile(`^[CGD][A-Z0-9]{8,}$`)

const slackPostMessage = "https://slack.com/api/chat.postMessage"

// Slack posts through the Slack Web API with a bot token (xoxb-…) to each
// channel — the Slack app a client installs in its own workspace. Alerts are
// laid out like a status page's: a coloured bar, a headline, one line per
// fact, a button to the probe's page.
type Slack struct {
	token    string
	channels []string
	api      string
	client   *http.Client
}

// NewSlack checks the token and channel IDs at startup, before any check
// runs: the admin form shows the mistake instead of a failed send later.
func NewSlack(token string, channels []string) (*Slack, error) {
	token = strings.TrimSpace(token)
	if rest, ok := strings.CutPrefix(token, "xoxb-"); !ok || rest == "" {
		return nil, fmt.Errorf("slack: the bot token starts with xoxb- (OAuth & Permissions → Bot User OAuth Token)")
	}
	if len(channels) == 0 {
		return nil, fmt.Errorf("slack: give the channel ID (C0…), shown at the bottom of the channel details")
	}
	s := &Slack{token: token, api: slackPostMessage, client: &http.Client{}}
	for _, ch := range channels {
		ch = strings.TrimSpace(ch)
		if !slackChannelID.MatchString(ch) {
			return nil, fmt.Errorf("slack: %q is not a channel ID — use the ID (C0…) from the channel details, not its name", ch)
		}
		s.channels = append(s.channels, ch)
	}
	return s, nil
}

// Send lays out a plain title and message (the admin's test, an agent's hub
// watch).
func (s *Slack) Send(ctx context.Context, title, message string) error {
	return s.SendAlert(ctx, Alert{Title: title, Message: message})
}

func (s *Slack) SendAlert(ctx context.Context, a Alert) error {
	var errs []error
	for _, ch := range s.channels {
		body, err := json.Marshal(slackMessage(ch, a))
		if err != nil {
			return err
		}
		if err := s.post(ctx, body); err != nil {
			errs = append(errs, fmt.Errorf("slack %s: %w", ch, err))
		}
	}
	return errors.Join(errs...)
}

// slackHints turns the API's error codes into what to fix.
var slackHints = map[string]string{
	"not_in_channel":    "invite the app to the channel (/invite @the-app)",
	"channel_not_found": "unknown channel ID, or a private channel the app was not invited to",
	"invalid_auth":      "the bot token is wrong",
	"token_revoked":     "the bot token was revoked: reinstall the app",
	"account_inactive":  "the bot token was revoked: reinstall the app",
	"missing_scope":     "the app lacks the chat:write scope",
	"is_archived":       "the channel is archived",
}

func (s *Slack) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return WithoutURL(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode) // the body may echo the request
	}
	var r struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("unreadable answer: %w", err)
	}
	if !r.OK {
		if hint, ok := slackHints[r.Error]; ok {
			return fmt.Errorf("%s: %s", r.Error, hint)
		}
		return errors.New(r.Error)
	}
	return nil
}

const (
	slackRed   = "#E01E5A"
	slackGreen = "#2EB67D"
	slackAmber = "#ECB22E"
	slackBlue  = "#36C5F0"
	slackGrey  = "#9E9EA6"
)

// slackMessage is the chat.postMessage payload of an alert for one channel:
// the headline above, the facts and buttons in a coloured attachment, and a
// plain text for notifications and screen readers.
func slackMessage(channel string, a Alert) map[string]any {
	l := a.layout()
	var lines []string
	for _, f := range l.facts {
		lines = append(lines, "*"+slackEscape(f.Label)+":* "+slackFact(f))
	}
	if l.body != "" {
		lines = append(lines, slackEscape(l.body))
	}
	body := strings.Join(lines, "\n")
	if len(body) > 2900 { // a section holds 3000 characters
		body = body[:2900] + "…"
	}

	blocks := []any{}
	if body != "" {
		blocks = append(blocks, slackSection(body))
	}
	if page := a.PageURL(); page != "" {
		label := "Open eyoRadar"
		switch {
		case a.Monitor != "":
			label = "View probe"
		case a.Service != "":
			label = "View service"
		}
		buttons := []any{slackButton("page", label, page, true)}
		if dash := strings.TrimRight(a.Link, "/") + "/"; dash != page {
			buttons = append(buttons, slackButton("dashboard", "Dashboard", dash, false))
		}
		blocks = append(blocks, map[string]any{"type": "actions", "elements": buttons})
	}

	text := l.style.emoji + " " + l.headline
	if l.node != "" {
		text += " (" + l.node + ")"
	}
	msg := map[string]any{
		"channel":      channel,
		"text":         text,
		"blocks":       []any{slackSection("*" + l.style.emoji + " " + slackEscape(l.headline) + "*")},
		"unfurl_links": false,
		"unfurl_media": false,
	}
	if len(blocks) > 0 {
		msg["attachments"] = []any{map[string]any{"color": l.style.color, "blocks": blocks}}
	}
	return msg
}

func slackSection(mrkdwn string) map[string]any {
	return map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": mrkdwn}}
}

func slackButton(id, label, url string, primary bool) map[string]any {
	b := map[string]any{
		"type":      "button",
		"action_id": id,
		"text":      map[string]any{"type": "plain_text", "text": label},
		"url":       url,
	}
	if primary {
		b["style"] = "primary"
	}
	return b
}

// slackFact renders one fact's value: a time in the reader's time zone, an
// error text as code, a URL as a link.
func slackFact(f Fact) string {
	switch {
	case !f.At.IsZero():
		return fmt.Sprintf("<!date^%d^{date_short_pretty} {time_secs}|%s>", f.At.Unix(), f.At.Format("2006-01-02 15:04:05 MST"))
	case f.Code:
		return "`" + strings.ReplaceAll(slackEscape(f.Value), "`", "'") + "`"
	case strings.HasPrefix(f.Value, "http://") || strings.HasPrefix(f.Value, "https://"):
		return "<" + slackEscape(f.Value) + ">"
	}
	return slackEscape(f.Value)
}

// slackEscape escapes the three characters mrkdwn treats as markup.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
