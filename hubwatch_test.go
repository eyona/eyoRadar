package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHubWatch(t *testing.T) {
	var sent []string
	accept := true
	w := &hubWatch{hub: "https://hub", site: "edge1", after: 3 * time.Minute, send: func(title, _ string) bool {
		if accept {
			sent = append(sent, title)
		}
		return accept
	}}
	t0 := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return t0.Add(d) }

	// A restart shorter than after says nothing, before or after.
	w.observe(at(0), false, "connection refused")
	w.observe(at(90*time.Second), false, "connection refused")
	w.observe(at(2*time.Minute), true, "")
	w.observe(at(150*time.Second), true, "")
	if len(sent) != 0 {
		t.Fatalf("short restart alerted: %v", sent)
	}

	// An outage: one message once confirmed, none while it lasts.
	w.observe(at(10*time.Minute), false, "timeout")
	w.observe(at(13*time.Minute), false, "timeout")
	w.observe(at(20*time.Minute), false, "timeout")
	if len(sent) != 1 || !strings.Contains(sent[0], "HUB UNREACHABLE: seen from edge1") {
		t.Fatalf("outage: %v", sent)
	}
	// A lone answer in the middle of failures does not end it.
	w.observe(at(21*time.Minute), true, "")
	w.observe(at(22*time.Minute), false, "timeout")
	w.observe(at(23*time.Minute), true, "")
	if len(sent) != 1 {
		t.Fatalf("flap ended the outage: %v", sent)
	}
	w.observe(at(24*time.Minute), true, "")
	if len(sent) != 2 || !strings.Contains(sent[1], "HUB BACK") {
		t.Fatalf("recovery: %v", sent)
	}

	// The agent's own network is down too: the alert waits for a channel.
	accept = false
	w.observe(at(30*time.Minute), false, "no route")
	w.observe(at(34*time.Minute), false, "no route")
	accept = true
	w.observe(at(40*time.Minute), false, "no route")
	w.observe(at(41*time.Minute), false, "no route")
	if len(sent) != 3 || !strings.Contains(sent[2], "HUB UNREACHABLE") {
		t.Fatalf("delayed send: %v", sent)
	}
}

func TestHubWatchTickJitter(t *testing.T) {
	var sent []string
	w := &hubWatch{hub: "https://hub", site: "edge1", after: time.Minute, send: func(title, message string) bool {
		sent = append(sent, message)
		return true
	}}
	t0 := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	w.observe(t0, false, "refused")
	w.observe(t0.Add(30*time.Second), false, "refused")
	w.observe(t0.Add(time.Minute-time.Millisecond), false, "refused") // the ticker lands a hair short
	if len(sent) != 1 || !strings.Contains(sent[0], "for 1m (refused)") {
		t.Fatalf("got %q", sent)
	}
}

func TestHubAnswered(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, true},
		{&statusError{code: 401}, true}, // the hub refused: alive
		{&statusError{code: 503}, false},
		{errors.New("dial tcp: connection refused"), false},
	} {
		if got := hubAnswered(c.err); got != c.want {
			t.Errorf("hubAnswered(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestRoundDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second:               "45s",
		time.Minute - time.Millisecond: "1m",
		3*time.Minute + 20*time.Second: "3m",
		time.Hour + 5*time.Minute:      "1h5m",
		2 * time.Hour:                  "2h",
	} {
		if got := roundDuration(d); got != want {
			t.Errorf("roundDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
