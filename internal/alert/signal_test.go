package alert

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"eyoradar/internal/config"
)

func TestSignal(t *testing.T) {
	var got map[string]any
	status := 201
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("method=%s content-type=%s", r.Method, r.Header.Get("Content-Type"))
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	s := NewSignal(srv.URL, nil, "+33639980001", []string{"+33639980002", "+33639980001"})
	if err := s.Send(context.Background(), "[eyoRadar] DOWN: web", "web — boom"); err != nil {
		t.Fatal(err)
	}
	if got["number"] != "+33639980001" {
		t.Errorf("number = %v", got["number"])
	}
	if recs, _ := got["recipients"].([]any); len(recs) != 2 || recs[0] != "+33639980002" {
		t.Errorf("recipients = %v", got["recipients"])
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, "DOWN: web") || !strings.Contains(msg, "boom") {
		t.Errorf("message = %q", got["message"])
	}

	status = 400
	if err := s.Send(context.Background(), "t", "m"); err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Errorf("err = %v", err)
	}
}

// TestSignalBasicAuthFromURL proves that embedding credentials in the gateway
// URL (https://api:TOKEN@host/v2/send) makes Go send an Authorization: Basic
// header — the way to authenticate to a secured-signal-api gateway without any
// code change (and the only form clients like Uptime Kuma can also use).
func TestSignalBasicAuthFromURL(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(201)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	u.User = url.UserPassword("api", "s3cr3t-token")
	u.Path = "/v2/send"

	s := NewSignal(u.String(), nil, "+336", []string{"+337"})
	if err := s.Send(context.Background(), "t", "m"); err != nil {
		t.Fatal(err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("api:s3cr3t-token"))
	if gotAuth != want {
		t.Errorf("Authorization = %q, want %q", gotAuth, want)
	}
}

// TestSignalGatewayFailover proves the notifier tries gateways in order: a dead
// primary must not swallow the alert — the secondary delivers it.
func TestSignalGatewayFailover(t *testing.T) {
	var hits []string
	// Primary always fails; secondary accepts.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "down")
		w.WriteHeader(502)
	}))
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "up")
		w.WriteHeader(201)
	}))
	defer up.Close()

	s := NewSignal(down.URL, []string{up.URL}, "+336", []string{"+337"})
	if err := s.Send(context.Background(), "t", "m"); err != nil {
		t.Fatalf("failover should have delivered via the secondary: %v", err)
	}
	if len(hits) != 2 || hits[0] != "down" || hits[1] != "up" {
		t.Errorf("gateway order = %v, want [down up]", hits)
	}

	// Both down → an error naming the failure, not a silent drop.
	only := NewSignal(down.URL, []string{down.URL}, "+336", []string{"+337"})
	if err := only.Send(context.Background(), "t", "m"); err == nil {
		t.Error("expected an error when every gateway fails")
	}
}

func TestBuildNotifiersSignal(t *testing.T) {
	ns, err := BuildNotifiers(map[string]config.Alert{
		"sig": {Type: "signal", URL: "http://h/v2/send", Number: "+336", Recipients: []string{"+337"}},
	})
	if err != nil || ns["sig"] == nil {
		t.Fatalf("BuildNotifiers: %v", err)
	}
}

// An alert from the engine reaches Signal laid out: headline, facts, page.
func TestSignalSendAlert(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(201)
	}))
	defer srv.Close()
	s := NewSignal(srv.URL, nil, "+33600000000", []string{"+33600000001"})
	err := s.SendAlert(context.Background(), Alert{
		Title: "[eyoRadar] DOWN: [edge3] museum", Message: "[edge3] museum — HTTP 403 (3 consecutive failures)",
		Link: "https://radar.example", Monitor: "museum",
		Facts: []Fact{{Label: "Root cause", Value: "HTTP 403", Code: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "🔴 Incident started on museum\nNode: edge3\nRoot cause: HTTP 403\nhttps://radar.example/monitor/museum"
	if got["message"] != want {
		t.Errorf("message = %q, want %q", got["message"], want)
	}
}
