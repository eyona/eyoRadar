package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The token from shoutrrr's own documentation: the shape of a real one.
const docToken = "xoxb-" + "123456789012-1234567890123-4mt0t4l1YL3g1T5L4cK70k3N"

func TestSlackRejectsCommonMistakes(t *testing.T) {
	if _, err := NewSlack(docToken, []string{"C001CH4NN3L", " G0PRIVATE01 "}); err != nil {
		t.Fatalf("valid token and channels: %v", err)
	}
	for _, c := range []struct {
		token    string
		channels []string
		want     string
	}{
		{"xoxp-123-456-abc", []string{"C001CH4NN3L"}, "xoxb-"},                // a user token
		{"", []string{"C001CH4NN3L"}, "xoxb-"},                                // ${VAR} not set
		{docToken, nil, "channel ID"},                                         // channel forgotten
		{docToken, []string{"#supervision"}, "not a channel ID"},              // the name, not the ID
		{"https://hooks.slack.com/services/T0/B0/x", []string{"C1"}, "xoxb-"}, // a webhook URL
	} {
		_, err := NewSlack(c.token, c.channels)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("NewSlack(%q, %v) = %v, want an error about %q", c.token, c.channels, err, c.want)
		}
	}
}

// slackServer stands in for chat.postMessage and records what it got.
func slackServer(t *testing.T, answer string) (*httptest.Server, *[]map[string]any, *[]string) {
	t.Helper()
	var got []map[string]any
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("payload: %v", err)
		}
		got = append(got, m)
		auth = append(auth, r.Header.Get("Authorization"))
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, &got, &auth
}

func TestSlackSendsToEachChannel(t *testing.T) {
	srv, got, auth := slackServer(t, `{"ok":true}`)
	s, _ := NewSlack(docToken, []string{"C001CH4NN3L", "C002CH4NN3L"})
	s.api = srv.URL
	err := s.SendAlert(context.Background(), Alert{
		Title: "[eyoRadar] DOWN: [hub] museum", Message: "[hub] museum — HTTP 403 (3 consecutive failures)",
		Link: "https://eyoradar.example", Monitor: "museum",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 || (*got)[0]["channel"] != "C001CH4NN3L" || (*got)[1]["channel"] != "C002CH4NN3L" {
		t.Fatalf("posted %v", *got)
	}
	if (*auth)[0] != "Bearer "+docToken {
		t.Errorf("authorization header not set")
	}
}

// Slack answers 200 with ok:false: the error names the fix, never the token.
func TestSlackErrorsSayWhatToFix(t *testing.T) {
	srv, _, _ := slackServer(t, `{"ok":false,"error":"not_in_channel"}`)
	s, _ := NewSlack(docToken, []string{"C001CH4NN3L"})
	s.api = srv.URL
	err := s.Send(context.Background(), "[eyoRadar] test", "Test alert")
	if err == nil || !strings.Contains(err.Error(), "/invite") || !strings.Contains(err.Error(), "C001CH4NN3L") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "4mt0t4l1") {
		t.Fatalf("the token leaked: %v", err)
	}
}

// layout renders an alert and returns the headline, the attachment's colour,
// its text and its buttons' URLs.
func layout(t *testing.T, a Alert) (headline, color, body string, buttons []string, text string) {
	t.Helper()
	raw, _ := json.Marshal(slackMessage("C001CH4NN3L", a))
	var m struct {
		Text   string `json:"text"`
		Blocks []struct {
			Text struct{ Text string } `json:"text"`
		} `json:"blocks"`
		Attachments []struct {
			Color  string `json:"color"`
			Blocks []struct {
				Type     string                 `json:"type"`
				Text     struct{ Text string }  `json:"text"`
				Elements []struct{ URL string } `json:"elements"`
			} `json:"blocks"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	headline = m.Blocks[0].Text.Text
	if len(m.Attachments) == 1 {
		color = m.Attachments[0].Color
		for _, b := range m.Attachments[0].Blocks {
			switch b.Type {
			case "section":
				body = b.Text.Text
			case "actions":
				for _, e := range b.Elements {
					buttons = append(buttons, e.URL)
				}
			}
		}
	}
	return headline, color, body, buttons, m.Text
}

func TestSlackLayout(t *testing.T) {
	started := time.Date(2026, 10, 12, 21, 55, 9, 0, time.UTC)
	head, color, body, buttons, text := layout(t, Alert{
		Title:   "[eyoRadar] DOWN: [edge3] museum",
		Message: "[edge3] museum — Get: connection timeout (3 consecutive failures)",
		Link:    "https://eyoradar.example/",
		Monitor: "museum",
		Facts: []Fact{
			{Label: "Checked URL", Value: "https://www.museum.example/?a=1&b=<2>"},
			{Label: "Started at", At: started},
			{Label: "Root cause", Value: "Get: connection `timeout`", Code: true},
		},
	})
	if head != "*🔴 Incident started on museum*" || color != slackRed {
		t.Errorf("headline %q, colour %s", head, color)
	}
	if text != "🔴 Incident started on museum (edge3)" {
		t.Errorf("notification text %q", text)
	}
	for _, want := range []string{
		"*Node:* edge3",
		"*Checked URL:* <https://www.museum.example/?a=1&amp;b=&lt;2&gt;>",
		fmt.Sprintf("*Started at:* <!date^%d^{date_short_pretty} {time_secs}|2026-10-12 21:55:09 UTC>", started.Unix()),
		"*Root cause:* `Get: connection 'timeout'`",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "consecutive failures") {
		t.Errorf("the facts replace the message:\n%s", body)
	}
	if len(buttons) != 2 || buttons[0] != "https://eyoradar.example/monitor/museum" || buttons[1] != "https://eyoradar.example/" {
		t.Errorf("buttons %v", buttons)
	}
}

// Alerts sent as plain text (perf, lab vitals, an agent's hub watch) keep
// their message, without the subject the headline already gives.
func TestSlackLayoutFromText(t *testing.T) {
	for _, c := range []struct {
		title, message    string
		head, color, body string
	}{
		{"[eyoRadar] PERF DRIFT: [hub] leblob", "[hub] leblob — server time 900 ms, +80% vs baseline 500 ms",
			"*🐢 Server slower on leblob*", slackAmber, "*Node:* hub\nserver time 900 ms, +80% vs baseline 500 ms"},
		{"[eyoRadar] LCP DRIFT CLEARED: [hub] museum", "[hub] museum — back within its reference",
			"*🟢 LCP DRIFT CLEARED on museum*", slackGreen, "*Node:* hub\nback within its reference"},
		{"[eyoRadar] PAGE WEIGHT: [hub] leblob", "[hub] leblob — page 10 MB",
			"*🟠 PAGE WEIGHT on leblob*", slackAmber, "*Node:* hub\npage 10 MB"},
		{"[eyoRadar] test", "Test alert from eyoRadar",
			"*ℹ️ test*", slackGrey, "Test alert from eyoRadar"},
	} {
		head, color, body, buttons, _ := layout(t, Alert{Title: c.title, Message: c.message})
		if head != c.head || color != c.color || body != c.body {
			t.Errorf("%s:\n got %q %s %q\nwant %q %s %q", c.title, head, color, body, c.head, c.color, c.body)
		}
		if len(buttons) != 0 {
			t.Errorf("%s: buttons without a public URL: %v", c.title, buttons)
		}
	}
}

func TestSlackServiceButton(t *testing.T) {
	head, color, _, buttons, _ := layout(t, Alert{
		Title: "[eyoRadar] CONSOLIDATED UP: museum", Link: "https://eyoradar.example", Service: "museum",
		Facts: []Fact{{Label: "Members", Value: "🟢 hub/museum   🟢 edge3/museum"}},
	})
	if head != "*🟢 Service back up: museum*" || color != slackGreen || buttons[0] != "https://eyoradar.example/service/museum" {
		t.Errorf("%q %s %v", head, color, buttons)
	}
}
