package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// maintenanceHours are the window lengths offered: long enough for a
// deployment, short enough that a forgotten window does not hide an outage.
var maintenanceHours = []int{1, 2, 3, 4, 6}

const maxMaintenanceReason = 200

// SetMaintenance wires the hub's maintenance windows: announce sends a
// message on a probe's channels, changed refreshes the alert engine and
// announces any window that just ended, active answers from the engine's view
// (in memory, so the dashboard asks it for every card). Without it (an agent,
// which alerts nobody) the pages offer no maintenance.
func (s *Server) SetMaintenance(announce func(monitor, title, message string, facts ...alert.Fact), changed func(), active func(monitor string, t time.Time) bool) {
	s.maintAnnounce, s.maintChanged, s.maintActive = announce, changed, active
}

func (s *Server) underMaintenance(monitor string) bool {
	return s.maintActive != nil && s.maintActive(monitor, time.Now())
}

// MaintView is the maintenance box of a detail page.
type MaintView struct {
	Monitor string
	Active  *MaintWindow  // the window running now
	Recent  []MaintWindow // windows over the errors span, newest first
	Hours   []int
	windows []store.Maintenance
}

// MaintWindow is one window as the page shows it.
type MaintWindow struct {
	Start, End time.Time
	By         string
	Reason     string
	EndedBy    string
	Running    bool
}

// maintView builds the box for a probe, or nil where maintenance is not
// offered.
func (s *Server) maintView(monitor string, win chartWindow) *MaintView {
	if s.maintAnnounce == nil {
		return nil
	}
	if _, ok := monitorNamed(s.conf(), monitor); !ok {
		return nil
	}
	now := time.Now()
	ws, err := s.st.MaintenanceOverlapping(monitor, now.Add(-errorsSpan(win.Dur)), now.Add(time.Hour))
	if err != nil {
		slog.Error("loading maintenance windows", "monitor", monitor, "error", err)
	}
	v := &MaintView{Monitor: monitor, Hours: maintenanceHours, windows: ws}
	for i := len(ws) - 1; i >= 0; i-- {
		w := ws[i]
		mw := MaintWindow{Start: w.Start, End: w.End, By: w.CreatedBy, Reason: w.Reason, EndedBy: w.EndedBy, Running: w.Covers(now)}
		if mw.Running && v.Active == nil {
			v.Active = &mw
		}
		v.Recent = append(v.Recent, mw)
	}
	return v
}

// covers reports whether a check at t was inside one of the page's windows.
func (v *MaintView) covers(t time.Time) bool {
	if v == nil {
		return false
	}
	for _, w := range v.windows {
		if w.Covers(t) {
			return true
		}
	}
	return false
}

// maintMonitor resolves the probe a maintenance form names: one this node
// runs, that the user may see, on a node that offers maintenance.
func (s *Server) maintMonitor(r *http.Request) (config.Monitor, bool) {
	name := r.PostFormValue("monitor")
	m, ok := monitorNamed(s.conf(), name)
	if !ok || s.maintAnnounce == nil || !requestScope(r).monitor(s.conf(), name) {
		return config.Monitor{}, false
	}
	return m, true
}

func maintHours(r *http.Request) (time.Duration, bool) {
	h, err := strconv.Atoi(r.PostFormValue("hours"))
	if err != nil {
		return 0, false
	}
	for _, ok := range maintenanceHours {
		if h == ok {
			return time.Duration(h) * time.Hour, true
		}
	}
	return 0, false
}

// maintenanceStart opens a window on a probe, from now. Any signed-in user who
// can see the probe may: the window is announced on the probe's channels and
// listed on its page, so muting it never goes unnoticed.
func (s *Server) maintenanceStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	r.ParseForm()
	m, ok := s.maintMonitor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, ok := maintHours(r)
	if !ok {
		http.Error(w, "pick a duration between 1h and 6h", http.StatusBadRequest)
		return
	}
	reason := strings.Join(strings.Fields(r.PostFormValue("reason")), " ")
	if reason == "" || len(reason) > maxMaintenanceReason {
		http.Error(w, fmt.Sprintf("say why, in at most %d characters: it is sent with the announcement", maxMaintenanceReason), http.StatusBadRequest)
		return
	}
	by := currentUser(r).Username
	now := time.Now()
	win, err := s.st.StartMaintenance(m.Name, by, reason, now, now.Add(d))
	if errors.Is(err, store.ErrMaintenanceActive) {
		http.Error(w, "a maintenance window is already running on this probe: extend or end it", http.StatusConflict)
		return
	}
	if err != nil {
		slog.Error("starting maintenance", "monitor", m.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	slog.Info("maintenance started", "monitor", m.Name, "by", by, "until", win.End, "reason", reason)
	s.maintChanged()
	s.maintAnnounce(m.Name, "[eyoRadar] MAINTENANCE: "+m.Name,
		fmt.Sprintf("%s: maintenance window opened by %s %s — %s. Its alerts are muted on every node, and the window is left out of uptime.",
			m.Name, by, alert.MaintenanceLabel(win), reason),
		alert.Fact{Label: "Opened by", Value: by},
		alert.Fact{Label: "Until", At: win.End},
		alert.Fact{Label: "Reason", Value: reason},
		alert.Fact{Label: "Meanwhile", Value: "alerts muted on every node, left out of uptime"})
	http.Redirect(w, r, backTo(r), http.StatusSeeOther)
}

// maintenanceExtend moves the running window's end to a new length from now:
// longer, or shorter.
func (s *Server) maintenanceExtend(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	r.ParseForm()
	m, ok := s.maintMonitor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	d, ok := maintHours(r)
	if !ok {
		http.Error(w, "pick a duration between 1h and 6h", http.StatusBadRequest)
		return
	}
	now := time.Now()
	win, ok := s.runningWindow(w, m.Name, now)
	if !ok {
		return
	}
	by := currentUser(r).Username
	if ok, err := s.st.SetMaintenanceEnd(win.ID, now.Add(d), "", now); err != nil || !ok {
		http.Error(w, "the window has just ended", http.StatusConflict)
		return
	}
	slog.Info("maintenance changed", "monitor", m.Name, "by", by, "until", now.Add(d))
	s.maintChanged()
	s.maintAnnounce(m.Name, "[eyoRadar] MAINTENANCE CHANGED: "+m.Name,
		fmt.Sprintf("%s: %s moved the end of the maintenance window to %s.", m.Name, by, now.Add(d).Format("15:04 MST")),
		alert.Fact{Label: "Changed by", Value: by},
		alert.Fact{Label: "Now until", At: now.Add(d)},
		alert.Fact{Label: "Reason", Value: win.Reason})
	http.Redirect(w, r, backTo(r), http.StatusSeeOther)
}

// maintenanceEnd ends the running window now; its end is announced, with the
// probe's state, like a window that ran its course.
func (s *Server) maintenanceEnd(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	r.ParseForm()
	m, ok := s.maintMonitor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	win, ok := s.runningWindow(w, m.Name, now)
	if !ok {
		return
	}
	by := currentUser(r).Username
	if _, err := s.st.SetMaintenanceEnd(win.ID, now, by, now); err != nil {
		slog.Error("ending maintenance", "monitor", m.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	slog.Info("maintenance ended", "monitor", m.Name, "by", by)
	s.maintChanged()
	http.Redirect(w, r, backTo(r), http.StatusSeeOther)
}

func (s *Server) runningWindow(w http.ResponseWriter, monitor string, now time.Time) (store.Maintenance, bool) {
	win, ok, err := s.st.ActiveMaintenance(monitor, now)
	if err != nil {
		slog.Error("loading maintenance", "monitor", monitor, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return win, false
	}
	if !ok {
		http.Error(w, "no maintenance window is running on this probe", http.StatusConflict)
	}
	return win, ok
}
