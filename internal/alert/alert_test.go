package alert

import (
	"testing"
	"time"
)

func TestPlainText(t *testing.T) {
	for _, c := range []struct {
		a    Alert
		want string
	}{
		{Alert{Title: "[eyoRadar] UP: [hub] museum", Message: "[hub] museum recovered after 3m22s", Link: "https://radar.example/", Monitor: "museum",
			Facts: []Fact{{Label: "Checked URL", Value: "https://www.museum.example/"}, {Label: "Duration", Value: "3m22s"}}},
			"🟢 Incident resolved on museum\nNode: hub\nChecked URL: https://www.museum.example/\nDuration: 3m22s\nhttps://radar.example/monitor/museum"},
		// Sent as text (perf, lab vitals): the message, without its subject.
		{Alert{Title: "[eyoRadar] PERF DRIFT: [hub] leblob", Message: "[hub] leblob — server time 900 ms, +80% vs baseline 500 ms"},
			"🐢 Server slower on leblob\nNode: hub\nserver time 900 ms, +80% vs baseline 500 ms"},
		// An agent's hub watch.
		{Alert{Title: "[eyoRadar] HUB UNREACHABLE: seen from edge1", Message: "The hub https://hub has not answered edge1 for 3m (timeout).", Link: "https://edge1.example"},
			"🔴 Hub unreachable, seen from edge1\nThe hub https://hub has not answered edge1 for 3m (timeout).\nhttps://edge1.example/"},
		{Alert{Title: "[eyoRadar] CONSOLIDATED DOWN: museum", Link: "https://radar.example", Service: "museum",
			Facts: []Fact{{Label: "Members", Value: "🔴 hub/museum   🔴 edge3/museum"}}},
			"🔴 Service down: museum\nMembers: 🔴 hub/museum   🔴 edge3/museum\nhttps://radar.example/service/museum"},
	} {
		if got := c.a.PlainText(); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.a.Title, got, c.want)
		}
	}
}

func TestPlainFactTimes(t *testing.T) {
	now := time.Date(2026, 10, 13, 10, 0, 0, 0, time.Local)
	today := Fact{Label: "Started at", At: time.Date(2026, 10, 13, 9, 55, 9, 0, time.Local)}
	if got, want := plainFact(today, now), today.At.Format("15:04:05 MST"); got != want {
		t.Errorf("today = %q, want %q", got, want)
	}
	tomorrow := Fact{Label: "Until", At: time.Date(2026, 10, 14, 1, 30, 0, 0, time.Local)}
	if got, want := plainFact(tomorrow, now), tomorrow.At.Format("Mon 2 Jan 15:04 MST"); got != want {
		t.Errorf("tomorrow = %q, want %q", got, want)
	}
}
