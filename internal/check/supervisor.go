package check

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"

	"eyoradar/internal/config"

	"gopkg.in/yaml.v3"
)

// Supervisor owns the set of running per-monitor check goroutines and keeps it
// in sync with a desired monitor list. It manages only producers on the shared
// results channel — the single consumer and SQLite writer are untouched — so
// monitors can be added, edited or removed at runtime without restarting the
// service. All methods are safe for concurrent use.
type Supervisor struct {
	site string
	out  chan<- Result

	mu      sync.Mutex
	running map[string]*task
}

type task struct {
	cancel context.CancelFunc
	hash   string
	done   chan struct{}
}

func NewSupervisor(site string, out chan<- Result) *Supervisor {
	return &Supervisor{site: site, out: out, running: map[string]*task{}}
}

// Reconcile diffs the desired monitor set against the running one: it starts new
// monitors, restarts those whose configuration changed, and stops those that
// disappeared. A monitor that fails to build is logged and skipped (it does not
// abort the whole reconcile). ctx bounds the lifetime of every started checker.
func (s *Supervisor) Reconcile(ctx context.Context, monitors []config.Monitor) {
	s.mu.Lock()
	defer s.mu.Unlock()

	desired := make(map[string]config.Monitor, len(monitors))
	for _, m := range monitors {
		desired[m.Name] = m
	}

	// Stop monitors that vanished.
	for name, t := range s.running {
		if _, ok := desired[name]; !ok {
			s.stopTask(name, t)
		}
	}

	// Start new / restart changed.
	for name, m := range desired {
		h := monitorHash(m)
		if t, ok := s.running[name]; ok {
			if t.hash == h {
				continue // unchanged
			}
			s.stopTask(name, t) // config changed: restart
		}
		checker, err := New(m)
		if err != nil {
			slog.Error("supervisor: skipping monitor", "monitor", name, "error", err)
			continue
		}
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func(m config.Monitor) {
			defer close(done)
			Run(cctx, s.site, m, checker, s.out)
		}(m)
		s.running[name] = &task{cancel: cancel, hash: h, done: done}
	}
}

// stopTask cancels a checker and waits for it to finish. Caller holds s.mu.
func (s *Supervisor) stopTask(name string, t *task) {
	t.cancel()
	<-t.done
	delete(s.running, name)
}

// StopAll cancels every running checker and waits for them to exit.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, t := range s.running {
		t.cancel()
		<-t.done
		delete(s.running, name)
	}
}

// Count returns the number of currently running checkers (for diagnostics/tests).
func (s *Supervisor) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.running)
}

func monitorHash(m config.Monitor) string {
	b, _ := yaml.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
