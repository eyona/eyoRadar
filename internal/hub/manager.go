package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"eyoradar/internal/check"
	"eyoradar/internal/config"
)

// Manager owns the running agent pollers and keeps them in sync with the desired
// agent list, the same reconcile pattern as the check supervisor. Pollers are
// producers on the shared results channel; adding, editing or removing an agent
// at runtime starts/restarts/stops its poller without restarting the service.
type Manager struct {
	out  chan<- check.Result
	reap Reaper

	mu      sync.Mutex
	running map[string]*pollerTask
}

// SetReaper wires a reconcile callback into every poller the manager starts
// (see Reaper). Call before Reconcile.
func (m *Manager) SetReaper(r Reaper) { m.reap = r }

type pollerTask struct {
	cancel context.CancelFunc
	hash   string
	done   chan struct{}
}

func NewManager(out chan<- check.Result) *Manager {
	return &Manager{out: out, running: map[string]*pollerTask{}}
}

// Reconcile starts new pollers, restarts those whose config changed and stops
// those whose agent disappeared. ctx bounds every started poller.
func (m *Manager) Reconcile(ctx context.Context, agents []config.Agent) {
	m.mu.Lock()
	defer m.mu.Unlock()

	desired := make(map[string]config.Agent, len(agents))
	for _, a := range agents {
		desired[a.Site] = a
	}
	for site, t := range m.running {
		if _, ok := desired[site]; !ok {
			m.stop(site, t)
		}
	}
	for site, a := range desired {
		h := agentHash(a)
		if t, ok := m.running[site]; ok {
			if t.hash == h {
				continue
			}
			m.stop(site, t)
		}
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		p := NewPoller(a)
		p.SetReaper(m.reap)
		go func() {
			defer close(done)
			p.Run(cctx, m.out)
		}()
		m.running[site] = &pollerTask{cancel: cancel, hash: h, done: done}
	}
}

func (m *Manager) stop(site string, t *pollerTask) {
	t.cancel()
	<-t.done
	delete(m.running, site)
}

// StopAll cancels every poller and waits for them to exit.
func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for site, t := range m.running {
		t.cancel()
		<-t.done
		delete(m.running, site)
	}
}

// Count returns the number of running pollers (diagnostics/tests).
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.running)
}

func agentHash(a config.Agent) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d", a.Site, a.URL, a.Token, a.PollInterval, a.StaleAfter)))
	return hex.EncodeToString(sum[:])
}
