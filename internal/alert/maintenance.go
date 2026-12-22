package alert

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"eyoradar/internal/store"
)

// maintenanceSet is the engine's view of the maintenance windows, by probe
// name. It is read from every result and from the web handlers, hence its own
// lock.
type maintenanceSet struct {
	mu      sync.RWMutex
	windows map[string][]store.Maintenance
	down    map[key]bool // copy of each check's down state, for MonitorStatus
}

// SetMaintenance replaces the windows the engine honours: every window still
// running or recently ended, so a result that reaches the hub late from an
// agent is judged by the window it was measured in.
func (e *Engine) SetMaintenance(ws []store.Maintenance) {
	m := make(map[string][]store.Maintenance, len(ws))
	for _, w := range ws {
		m[w.Monitor] = append(m[w.Monitor], w)
	}
	e.maint.mu.Lock()
	e.maint.windows = m
	e.maint.mu.Unlock()
}

// InMaintenance reports whether monitor was under maintenance at t.
func (e *Engine) InMaintenance(monitor string, t time.Time) bool {
	e.maint.mu.RLock()
	defer e.maint.mu.RUnlock()
	for _, w := range e.maint.windows[monitor] {
		if w.Covers(t) {
			return true
		}
	}
	return false
}

// NotifyMaintenance announces a window's start, change or end on the probe's
// channels. It is never muted: a window that silences a probe must be seen by
// whoever receives its alerts.
func (e *Engine) NotifyMaintenance(monitor, title, message string, facts ...Fact) {
	_, _, notifiers := e.policyFor(monitor)
	e.notify(notifiers, Alert{Title: title, Message: message, Monitor: monitor, Facts: facts})
}

// noteState copies a check's down state where MonitorStatus can read it from
// another goroutine (the pipeline owns e.states).
func (e *Engine) noteState(k key, down bool) {
	e.maint.mu.Lock()
	if e.maint.down == nil {
		e.maint.down = map[key]bool{}
	}
	e.maint.down[k] = down
	e.maint.mu.Unlock()
}

// MonitorStatus summarises a probe's state on every node, for the end of a
// maintenance: "up on hub, edge3; DOWN on edge2".
func (e *Engine) MonitorStatus(monitor string) string {
	e.maint.mu.RLock()
	var up, down []string
	for k, isDown := range e.maint.down {
		if k.monitor != monitor {
			continue
		}
		if isDown {
			down = append(down, k.site)
		} else {
			up = append(up, k.site)
		}
	}
	e.maint.mu.RUnlock()
	sort.Strings(up)
	sort.Strings(down)
	var parts []string
	if len(up) > 0 {
		parts = append(parts, "up on "+strings.Join(up, ", "))
	}
	if len(down) > 0 {
		parts = append(parts, "DOWN on "+strings.Join(down, ", "))
	}
	if len(parts) == 0 {
		return "no result yet"
	}
	return strings.Join(parts, "; ")
}

func (e *Engine) mutedByMaintenance(monitor, title string, t time.Time) bool {
	if !e.InMaintenance(monitor, t) {
		return false
	}
	slog.Info("alert muted by maintenance", "monitor", monitor, "title", title)
	return true
}

// serviceInMaintenance reports whether every member of a service is under
// maintenance: only then is a consolidation alert about the window itself.
func (e *Engine) serviceInMaintenance(name string, t time.Time) bool {
	svc, ok := e.service(name)
	if !ok || len(svc.Members) == 0 {
		return false
	}
	for _, m := range svc.Members {
		if !e.InMaintenance(m.Monitor, t) {
			return false
		}
	}
	return true
}

// MaintenanceLabel words a window for a message: "for 2h (until 15:30)".
func MaintenanceLabel(w store.Maintenance) string {
	d := w.End.Sub(w.Start).Round(time.Minute)
	return fmt.Sprintf("for %s (until %s)", strings.TrimSuffix(strings.TrimSuffix(d.String(), "0s"), "0m"), w.End.Format("15:04 MST"))
}
