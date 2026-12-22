package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/check"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type recNotifier struct {
	mu   sync.Mutex
	sent []string
}

func (n *recNotifier) Send(_ context.Context, title, message string) error {
	n.mu.Lock()
	n.sent = append(n.sent, title+" | "+message)
	n.mu.Unlock()
	return nil
}

func (n *recNotifier) wait(t *testing.T, count int) []string {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		n.mu.Lock()
		got := append([]string(nil), n.sent...)
		n.mu.Unlock()
		if len(got) >= count {
			return got
		}
	}
	t.Fatalf("waited for %d messages", count)
	return nil
}

// The end of a window is announced once, with the probe's state on each node.
func TestMaintenanceKeeperAnnouncesTheEnd(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Site: "hub", Monitors: []config.Monitor{{Name: "web", Type: "ping", Host: "h", FailureThreshold: 1, Alerts: []string{"n"}}}}
	n := &recNotifier{}
	engine, err := alert.NewEngine(cfg, st, map[string]alert.Notifier{"n": n})
	if err != nil {
		t.Fatal(err)
	}
	k := &maintenanceKeeper{st: st, engine: engine}
	now := time.Now()
	if _, err := st.StartMaintenance("web", "alice", "upgrade", now.Add(-time.Hour), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	k.sync(now.Add(-30 * time.Minute)) // inside: the engine learns the window
	engine.Process(check.Result{Site: "hub", Monitor: "web", Time: now.Add(-10 * time.Minute), OK: false, Message: "refused"})
	engine.Process(check.Result{Site: "edge1", Monitor: "web", Time: now.Add(-10 * time.Minute), OK: true})

	k.sync(now)
	sent := n.wait(t, 1)
	if len(sent) != 1 || !strings.Contains(sent[0], "MAINTENANCE ENDED: web") || !strings.Contains(sent[0], "opened by alice ran its course") ||
		!strings.Contains(sent[0], "up on edge1; DOWN on hub") {
		t.Fatalf("sent = %q", sent)
	}
	k.sync(now.Add(time.Minute))
	time.Sleep(50 * time.Millisecond)
	if got := n.wait(t, 1); len(got) != 1 {
		t.Fatalf("announced twice: %q", got)
	}
}
