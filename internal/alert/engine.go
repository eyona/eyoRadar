// Package alert turns check results into incidents and notifications.
package alert

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"eyoradar/internal/check"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// Notifier delivers one alert message on some channel.
type Notifier interface {
	Send(ctx context.Context, title, message string) error
}

const sendTimeout = 15 * time.Second

// key identifies a check across the multi-site dimension.
type key struct {
	site    string
	monitor string
}

// monitorState holds only runtime state. Config-derived values (threshold,
// realert, notifiers) are NOT cached here — they are resolved live from the
// config on every Process call (see policyFor), so admin edits take effect at
// once instead of being frozen at the monitor's first observation.
type monitorState struct {
	down         bool
	consecFails  int
	downSince    time.Time
	lastNotified time.Time
	// Warning tracking (aligned with upstream Gjallar 0.11): a
	// warning is an OK result carrying a condition worth surfacing (cert
	// nearing expiry, partial packet loss). No incident; WARNING is notified
	// once after threshold consecutive warning results (so a flapping
	// condition does not spam), WARNING CLEARED once on the first clean pass.
	// The state is seeded from the last stored result, so a restart or reload
	// never re-notifies a warning already sent.
	warning     bool
	consecWarns int
	// quietDown: the probe went down inside a maintenance window, so no
	// incident was opened and nobody was told. If it is still down once the
	// window ends, the DOWN goes out then.
	quietDown bool
}

// consolState tracks the aggregated up/down status of a service across its
// members.
type consolState struct {
	status string // "" (no baseline yet) | up | down
	// notifiers are not cached: resolved live from defaults at notify time.
}

// Engine is a per-(site,monitor) up/down state machine. Process must be called
// from a single goroutine (the pipeline consumer); notifier sends are dispatched
// asynchronously so a slow channel never blocks the pipeline.
type Engine struct {
	st        *store.Store
	notifiers map[string]Notifier
	states    map[key]*monitorState

	// Consolidation operates on services (explicit associations of probe members
	// across sites), keyed by service name.
	policy  string
	defAlts []string // defaults.alerts fallback
	defThr  int
	defRe   time.Duration
	consol  map[string]*consolState

	// The managed config (policy, defaults, per-monitor routing, services) and
	// notifiers are refreshed at runtime by SetConfig/SetNotifiers, so every read
	// from Process goes through cfgMu.
	cfgMu       sync.RWMutex
	monCfg      map[string]config.Monitor
	services    map[string]config.Service // name -> service
	memberIndex map[key][]string          // (site,monitor) -> service names
	nodeLink    string                    // this node's public URL, appended to every message

	maint maintenanceSet
}

// SetConfig refreshes the consolidation policy, defaults, per-monitor alert
// routing and services after the effective config changes at runtime.
func (e *Engine) SetConfig(cfg *config.Config) {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	e.policy = cfg.Consolidation
	e.nodeLink = cfg.PublicURL
	e.defAlts = cfg.Defaults.Alerts
	e.defThr = cfg.Defaults.FailureThreshold
	e.defRe = cfg.Defaults.Realert.D()
	e.monCfg = make(map[string]config.Monitor, len(cfg.Monitors))
	for _, m := range cfg.Monitors {
		e.monCfg[m.Name] = m
	}
	e.services = make(map[string]config.Service, len(cfg.Services))
	e.memberIndex = map[key][]string{}
	for _, sv := range cfg.Services {
		e.services[sv.Name] = sv
		for _, m := range sv.Members {
			k := key{m.Site, m.Monitor}
			e.memberIndex[k] = append(e.memberIndex[k], sv.Name)
		}
	}
}

// servicesFor returns the service names that include the given (site, monitor).
func (e *Engine) servicesFor(k key) []string {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return append([]string(nil), e.memberIndex[k]...)
}

func (e *Engine) service(name string) (config.Service, bool) {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	sv, ok := e.services[name]
	return sv, ok
}

// SetNotifiers swaps the notifier set after the alerts config changes.
func (e *Engine) SetNotifiers(n map[string]Notifier) {
	e.cfgMu.Lock()
	defer e.cfgMu.Unlock()
	e.notifiers = n
}

func (e *Engine) lookupCfg(name string) (config.Monitor, bool) {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	m, ok := e.monCfg[name]
	return m, ok
}

// defaults returns the current default threshold, realert and alert list.
func (e *Engine) defaults() (int, time.Duration, []string) {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.defThr, e.defRe, e.defAlts
}

func (e *Engine) consolPolicy() string {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.policy
}

// nodeURL returns this node's public URL (appended to alert messages), race-free.
func (e *Engine) nodeURL() string {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	return e.nodeLink
}

func (e *Engine) getNotifier(name string) (Notifier, bool) {
	e.cfgMu.RLock()
	defer e.cfgMu.RUnlock()
	n, ok := e.notifiers[name]
	return n, ok
}

// NewEngine builds the engine and seeds each local monitor's state from any open
// incident, so a restart neither re-fires DOWN alerts nor misses recovery.
// Agent-sourced (site,monitor) states are created lazily on first result.
func NewEngine(cfg *config.Config, st *store.Store, notifiers map[string]Notifier) (*Engine, error) {
	e := &Engine{
		st: st, notifiers: notifiers, states: map[key]*monitorState{},
		policy:      cfg.Consolidation,
		monCfg:      map[string]config.Monitor{},
		defAlts:     cfg.Defaults.Alerts,
		defThr:      cfg.Defaults.FailureThreshold,
		defRe:       cfg.Defaults.Realert.D(),
		consol:      map[string]*consolState{},
		services:    map[string]config.Service{},
		memberIndex: map[key][]string{},
	}
	e.SetConfig(cfg) // populate monCfg + services from the initial config
	site := cfg.Site
	if site == "" {
		site = "local"
	}
	for _, m := range cfg.Monitors {
		if _, err := e.ensureState(key{site, m.Name}); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// policyFor resolves the LIVE failure threshold, realert interval and alert
// routing for a monitor: its own config if present, else the defaults. Read on
// every Process call so admin edits (threshold, realert, channels) take effect
// immediately — the monitor state caches none of this.
func (e *Engine) policyFor(monitor string) (threshold int, realert time.Duration, notifiers []string) {
	threshold, realert, notifiers = e.defaults()
	if m, ok := e.lookupCfg(monitor); ok {
		threshold, realert, notifiers = m.FailureThreshold, m.Realert.D(), m.Alerts
	}
	if threshold == 0 {
		threshold = 3
	}
	return threshold, realert, notifiers
}

// ensureState returns the runtime state for k, creating it on first sight and
// seeding it from any open incident so a restart neither re-fires DOWN nor
// misses recovery — with downSince restored from the incident's real start.
func (e *Engine) ensureState(k key) (*monitorState, error) {
	if s, ok := e.states[k]; ok {
		return s, nil
	}
	s := &monitorState{}
	start, open, err := e.st.OpenIncidentStart(k.site, k.monitor)
	if err != nil {
		return nil, err
	}
	thr, _, _ := e.policyFor(k.monitor)
	if open {
		s.down = true
		s.consecFails = thr
		s.downSince = start
		if s.downSince.IsZero() || s.downSince.After(time.Now()) {
			s.downSince = time.Now() // guard against a missing/future timestamp
		}
		s.lastNotified = time.Now() // don't fire a realert reminder right after restart
	} else if last, has, err := e.st.LatestResult(k.site, k.monitor); err != nil {
		return nil, err
	} else if has && last.OK && last.Warning {
		// Resume a warning already notified before the restart/reload —
		// and, unlike a silent first-observation baseline, a warning that
		// began while we were down still gets notified.
		s.warning = true
		s.consecWarns = thr
	}
	e.states[k] = s
	return s, nil
}

func (e *Engine) Process(r check.Result) {
	site := r.Site
	if site == "" {
		site = "local"
	}
	k := key{site, r.Monitor}
	s, err := e.ensureState(k)
	if err != nil {
		slog.Error("seeding alert state", "site", site, "monitor", r.Monitor, "error", err)
		return
	}
	// Live config, re-read every result so admin edits apply at once.
	threshold, realert, notifiers := e.policyFor(r.Monitor)
	// Always name the node the alert is about, so a recipient knows which node
	// reported it (the hub alerts for its own probes and every agent's).
	label := "[" + site + "] " + r.Monitor
	// Under maintenance the state machine runs as usual, but tells nobody.
	quiet := e.InMaintenance(r.Monitor, r.Time)
	say := func(a Alert) {
		if quiet {
			slog.Info("alert muted by maintenance", "monitor", r.Monitor, "site", site, "title", a.Title)
			return
		}
		e.notify(notifiers, a)
	}
	checked := e.checkedFact(r.Monitor)

	switch {
	case r.OK && s.down:
		s.down = false
		s.consecFails = 0
		// Adopt any warning silently: one UP message carrying it, not UP
		// followed by WARNING.
		s.warning, s.consecWarns = r.Warning, 0
		if s.quietDown {
			s.quietDown = false // down and back inside the window: no incident, nothing to tell
			break
		}
		downFor := r.Time.Sub(s.downSince).Round(time.Second)
		if err := e.st.ResolveIncident(site, r.Monitor, r.Time); err != nil {
			slog.Error("resolving incident", "site", site, "monitor", r.Monitor, "error", err)
		}
		msg := fmt.Sprintf("%s recovered after %s", label, downFor)
		facts := append(checked, Fact{Label: "Duration", Value: downFor.String()})
		if s.warning {
			msg += " — " + r.Message
			facts = append(facts, Fact{Label: "Warning", Value: r.Message, Code: true})
		}
		say(Alert{Title: fmt.Sprintf("[eyoRadar] UP: %s", label), Message: msg, Monitor: r.Monitor, Facts: facts})
	case r.OK:
		s.consecFails = 0
		e.processWarning(s, r, label, threshold, checked, say)
	case !s.down:
		s.consecFails++
		if s.consecFails >= threshold {
			s.down = true
			s.downSince = r.Time
			s.lastNotified = r.Time
			s.warning, s.consecWarns = false, 0 // the incident supersedes any warning
			if quiet {
				s.quietDown = true
				slog.Info("down under maintenance", "monitor", r.Monitor, "site", site, "message", r.Message)
				break
			}
			if err := e.st.OpenIncident(site, r.Monitor, r.Message, r.Time); err != nil {
				slog.Error("opening incident", "site", site, "monitor", r.Monitor, "error", err)
			}
			say(Alert{
				Title:   fmt.Sprintf("[eyoRadar] DOWN: %s", label),
				Message: fmt.Sprintf("%s — %s (%d consecutive failures)", label, r.Message, s.consecFails),
				Monitor: r.Monitor,
				Facts: append(slices.Clone(checked), Fact{Label: "Started at", At: r.Time},
					Fact{Label: "Root cause", Value: r.Message, Code: true}),
			})
		}
	case s.quietDown && !quiet:
		// The window ended on a probe still down: the incident starts now,
		// and this is the DOWN nobody got.
		s.quietDown = false
		s.lastNotified = r.Time
		if err := e.st.OpenIncident(site, r.Monitor, r.Message, r.Time); err != nil {
			slog.Error("opening incident", "site", site, "monitor", r.Monitor, "error", err)
		}
		e.notify(notifiers, Alert{
			Title:   fmt.Sprintf("[eyoRadar] DOWN: %s", label),
			Message: fmt.Sprintf("%s — %s (still down after the maintenance window)", label, r.Message),
			Monitor: r.Monitor,
			Facts: append(slices.Clone(checked), Fact{Label: "Started at", At: r.Time},
				Fact{Label: "Root cause", Value: r.Message, Code: true},
				Fact{Label: "Note", Value: "still down after the maintenance window"}),
		})
	default: // already down and still failing: remind every realert interval
		if realert > 0 && r.Time.Sub(s.lastNotified) >= realert {
			s.lastNotified = r.Time
			downFor := r.Time.Sub(s.downSince).Round(time.Second)
			say(Alert{
				Title:   fmt.Sprintf("[eyoRadar] STILL DOWN: %s", label),
				Message: fmt.Sprintf("%s still down after %s — %s", label, downFor, r.Message),
				Monitor: r.Monitor,
				Facts: append(slices.Clone(checked), Fact{Label: "Started at", At: s.downSince},
					Fact{Label: "Down for", Value: downFor.String()},
					Fact{Label: "Root cause", Value: r.Message, Code: true}),
			})
		}
	}

	e.noteState(k, s.down)

	// Reconsolidate every service this (site, monitor) is a member of.
	for _, name := range e.servicesFor(k) {
		e.reconsolidateService(name)
	}
}

// processWarning handles an OK result for a monitor that is not down: enter
// the warning state after threshold consecutive warning results, leave it on
// the first clean pass. Each transition is notified once; the service is UP
// throughout, so no incident is involved.
func (e *Engine) processWarning(s *monitorState, r check.Result, label string, threshold int, checked []Fact, say func(Alert)) {
	if r.Warning {
		s.consecWarns++
		if !s.warning && s.consecWarns >= threshold {
			s.warning = true
			say(Alert{
				Title:   fmt.Sprintf("[eyoRadar] WARNING: %s", label),
				Message: fmt.Sprintf("%s — %s (%d consecutive warnings, service is up)", label, r.Message, s.consecWarns),
				Monitor: r.Monitor,
				Facts:   append(slices.Clone(checked), Fact{Label: "Warning", Value: r.Message, Code: true}),
			})
		}
		return
	}
	s.consecWarns = 0
	if s.warning {
		s.warning = false
		say(Alert{
			Title:   fmt.Sprintf("[eyoRadar] WARNING CLEARED: %s", label),
			Message: fmt.Sprintf("%s back to normal", label),
			Monitor: r.Monitor,
			Facts:   checked,
		})
	}
}

// reconsolidateService recomputes a service's aggregated status across its
// members and alerts when that status flips, including the divergence case
// (members disagree). Members with no result yet are ignored.
func (e *Engine) reconsolidateService(name string) {
	svc, ok := e.service(name)
	if !ok {
		return
	}
	type memberStatus struct {
		label, site string
		up          bool
	}
	var seen []memberStatus
	for _, m := range svc.Members {
		if s, ok := e.states[key{m.Site, m.Monitor}]; ok {
			seen = append(seen, memberStatus{m.Site + "/" + m.Monitor, m.Site, !s.down})
		}
	}
	if len(seen) == 0 {
		return // no member has reported yet
	}
	sort.Slice(seen, func(i, j int) bool { return seen[i].label < seen[j].label })

	up := 0
	for _, ss := range seen {
		if ss.up {
			up++
		}
	}
	total := len(seen)
	policy := e.consolPolicy()
	status := "down"
	if config.ConsolidatedUp(policy, up, total) {
		status = "up"
	}

	cs := e.consol[name]
	if cs == nil {
		cs = &consolState{}
		e.consol[name] = cs
	}
	if cs.status == status {
		return
	}
	notifiers := e.serviceNotifiers(svc) // live routing for consolidation alerts
	prev := cs.status
	cs.status = status
	if prev == "" {
		return // establish baseline silently; per-member alerts already fired
	}

	parts := make([]string, len(seen))
	nodes := make([]string, len(seen))
	for i, ss := range seen {
		state, dot := "DOWN", "🔴"
		if ss.up {
			state, dot = "UP", "🟢"
		}
		parts[i] = ss.label + " " + state
		nodes[i] = dot + " " + ss.label
	}
	breakdown := strings.Join(parts, ", ")
	facts := []Fact{
		{Label: "Members", Value: strings.Join(nodes, "   ")},
		{Label: "Policy", Value: fmt.Sprintf("%s (%d/%d up)", policy, up, total)},
	}
	if e.serviceInMaintenance(name, time.Now()) {
		slog.Info("alert muted by maintenance", "service", name, "status", status, "members", breakdown)
		return
	}
	if status == "down" && up > 0 {
		e.notify(notifiers, Alert{
			Title:   fmt.Sprintf("[eyoRadar] DIVERGENCE: %s", name),
			Message: fmt.Sprintf("%s: members diverge (%s policy) — %s", name, policy, breakdown),
			Service: name, Facts: facts,
		})
	} else {
		e.notify(notifiers, Alert{
			Title:   fmt.Sprintf("[eyoRadar] CONSOLIDATED %s: %s", strings.ToUpper(status), name),
			Message: fmt.Sprintf("%s consolidated %s (%d/%d members up) — %s", name, status, up, total, breakdown),
			Service: name, Facts: facts,
		})
	}
}

// NotifyPerf sends a web-performance drift warning (or its clearing) to the
// probe's channels — its own list, its group's route or the defaults, like
// every other alert of the probe. A drift is never an incident.
func (e *Engine) NotifyPerf(monitor, title, message string) {
	if e.mutedByMaintenance(monitor, title, time.Now()) {
		return
	}
	_, _, notifiers := e.policyFor(monitor)
	e.notify(notifiers, Alert{Title: title, Message: message, Monitor: monitor, Facts: e.checkedFact(monitor)})
}

// checkedFact names what a probe checks, when it is a URL.
func (e *Engine) checkedFact(monitor string) []Fact {
	if m, ok := e.lookupCfg(monitor); ok {
		if u := m.TargetURL(); u != "" {
			return []Fact{{Label: "Checked URL", Value: u}}
		}
	}
	return nil
}

// serviceNotifiers routes a service's consolidation alerts to every channel
// of its members — a client's service reaches the client's channel, as its
// per-member alerts do. A service none of whose members is configured here
// (agent-only probes) falls back to the default channels.
func (e *Engine) serviceNotifiers(svc config.Service) []string {
	var out []string
	known := false
	for _, mem := range svc.Members {
		m, ok := e.lookupCfg(mem.Monitor)
		if !ok {
			continue
		}
		known = true
		for _, a := range m.Alerts {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	if !known {
		_, _, out = e.defaults()
	}
	return out
}

func (e *Engine) notify(names []string, a Alert) {
	a.Link = e.nodeURL() // so the alert names the node it came from
	title, message := a.Title, a.Text()
	slog.Info("alert", "title", title, "message", message)
	sent := 0
	for _, name := range names {
		n, ok := e.getNotifier(name)
		if !ok {
			slog.Warn("alert routed to unknown notifier", "notifier", name, "title", title)
			continue
		}
		sent++
		go func(name string, n Notifier) {
			ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
			defer cancel()
			var err error
			if rich, ok := n.(AlertSender); ok {
				err = rich.SendAlert(ctx, a)
			} else {
				err = n.Send(ctx, title, message)
			}
			if err != nil {
				slog.Error("sending alert", "notifier", name, "error", err)
			}
		}(name, n)
	}
	if sent == 0 {
		slog.Warn("alert fired but no notifier was reached — set default alerts or the monitor's alerts list",
			"title", title, "routed_names", len(names))
	}
}
