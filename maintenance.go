package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/store"
)

// maintenanceLookback keeps recently ended windows in the engine's view: a
// result measured inside a window can reach the hub from an agent after it.
const maintenanceLookback = 2 * time.Hour

// maintenanceKeeper keeps the alert engine's view of the maintenance windows
// current, and announces each window's end once. The hub runs it; an agent
// alerts nobody, so it has none.
type maintenanceKeeper struct {
	st     *store.Store
	engine *alert.Engine
	mu     sync.Mutex // one sync at a time: a window's end is announced once
}

func (k *maintenanceKeeper) sync(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	ws, err := k.st.MaintenanceSince(now.Add(-maintenanceLookback))
	if err != nil {
		slog.Error("loading maintenance windows", "error", err)
		return
	}
	k.engine.SetMaintenance(ws)
	due, err := k.st.MaintenanceToAnnounce(now)
	if err != nil {
		slog.Error("listing ended maintenance windows", "error", err)
		return
	}
	for _, w := range due {
		how := "ran its course"
		if w.EndedBy != "" {
			how = "ended early by " + w.EndedBy
		}
		state := k.engine.MonitorStatus(w.Monitor)
		k.engine.NotifyMaintenance(w.Monitor, "[eyoRadar] MAINTENANCE ENDED: "+w.Monitor,
			fmt.Sprintf("%s: the maintenance window opened by %s %s. Alerts are back on. Now: %s.",
				w.Monitor, w.CreatedBy, how, state),
			alert.Fact{Label: "Window", Value: "opened by " + w.CreatedBy + ", " + how},
			alert.Fact{Label: "Now", Value: state},
			alert.Fact{Label: "Alerts", Value: "back on"})
		if err := k.st.MarkMaintenanceAnnounced(w.ID); err != nil {
			slog.Error("marking a maintenance end announced", "monitor", w.Monitor, "error", err)
		}
	}
}

func (k *maintenanceKeeper) loop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			k.sync(time.Now())
		case <-ctx.Done():
			return
		}
	}
}
