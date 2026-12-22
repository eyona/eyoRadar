package perf

import (
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// Notifier delivers a drift warning, or its clearing, to a probe's channels.
type Notifier interface {
	NotifyPerf(monitor, title, message string)
}

// Threshold is the drift percentage applying to a probe, and where it is set.
type Threshold struct {
	Pct       int
	Scope     string // "probe", "group" or "" (the default)
	Key       string // the group selector or the probe name
	UpdatedBy string
	UpdatedAt time.Time
}

// ThresholdFor resolves a probe's drift percentage: its own, else its group's,
// else the default.
func ThresholdFor(st *store.Store, p Params, m config.Monitor) (Threshold, error) {
	if d, ok, err := st.GetPerfDrift("probe", m.Name); err != nil || ok {
		return Threshold{Pct: d.Pct, Scope: "probe", Key: m.Name, UpdatedBy: d.UpdatedBy, UpdatedAt: d.UpdatedAt}, err
	}
	if sel := config.GroupSelector(m.Category, m.Group); sel != "" {
		if d, ok, err := st.GetPerfDrift("group", sel); err != nil || ok {
			return Threshold{Pct: d.Pct, Scope: "group", Key: sel, UpdatedBy: d.UpdatedBy, UpdatedAt: d.UpdatedAt}, err
		}
	}
	return Threshold{Pct: p.DefaultDrift}, nil
}

// LoadParams reads the admin-tuned parameters, defaults filled in.
func LoadParams(st *store.Store) (Params, error) {
	sp, err := st.GetPerfParams()
	if err != nil {
		return Defaults(), err
	}
	return Params{
		DefaultDrift: sp.DefaultDrift, Observation: sp.Observation, MinSamples: sp.MinSamples,
		Recent: sp.Recent, MinRecent: sp.MinRecent, MinFloor: sp.MinFloor, ClearPct: sp.ClearPct,
	}.WithDefaults(), nil
}

// Tracker runs the drift detection on the hub, fed by every stored timing.
// Parameters are read live, so an admin edit applies at the next sample.
type Tracker struct {
	st     *store.Store
	notify Notifier
	now    func() time.Time
}

func NewTracker(st *store.Store, n Notifier) *Tracker {
	return &Tracker{st: st, notify: n, now: time.Now}
}

func label(site, monitor string) string { return "[" + site + "] " + monitor }

func (t *Tracker) clear(site, monitor, why string) error {
	if err := t.st.SetDrifting(site, monitor, false); err != nil {
		return err
	}
	t.notify.NotifyPerf(monitor, "[eyoRadar] PERF DRIFT CLEARED: "+label(site, monitor), label(site, monitor)+" — "+why)
	return nil
}

// Observe advances a (site, probe)'s state after a new timing: start or
// restart the observation, freeze the reference once learned, then judge the
// recent server time on the probe's judge node, notifying on each change.
func (t *Tracker) Observe(site string, m config.Monitor) error {
	now := t.now()
	p, err := LoadParams(t.st)
	if err != nil {
		return err
	}
	sig := Signature(m.URL, m.CacheBust)
	b, ok, err := t.st.GetBaseline(site, m.Name)
	if err != nil {
		return err
	}
	if !ok || b.Signature != sig {
		if ok && b.Drifting {
			if err := t.clear(site, m.Name, "the measured URL changed, the reference is learned again"); err != nil {
				return err
			}
		}
		return t.st.StartObservation(site, m.Name, sig, now, "")
	}
	if b.Observing() {
		if now.Sub(b.StartedAt) < p.Observation {
			return nil
		}
		rows, err := t.st.TimingsSince(site, m.Name, b.StartedAt)
		if err != nil {
			return err
		}
		learned, ok := Learn(p, rows)
		if !ok {
			return nil // too few comparable samples yet: keep observing
		}
		learned.Site, learned.Monitor, learned.ComputedAt = site, m.Name, now
		return t.st.SaveBaseline(learned)
	}

	all, err := t.st.MonitorBaselines(m.Name)
	if err != nil {
		return err
	}
	if judge, _ := Judge(all); judge != site {
		if b.Drifting {
			return t.clear(site, m.Name, "now judged from node "+judge)
		}
		return nil
	}
	recent, err := t.st.TimingsSince(site, m.Name, now.Add(-p.Recent))
	if err != nil {
		return err
	}
	th, err := ThresholdFor(t.st, p, m)
	if err != nil {
		return err
	}
	a, ok := Assess(p, b, recent, th.Pct, b.Drifting)
	if !ok || a.Drifting == b.Drifting {
		return nil
	}
	if err := t.st.SetDrifting(site, m.Name, a.Drifting); err != nil {
		return err
	}
	if a.Drifting {
		t.notify.NotifyPerf(m.Name, "[eyoRadar] PERF DRIFT: "+label(site, m.Name), DriftMessage(label(site, m.Name), b, a))
	} else {
		t.notify.NotifyPerf(m.Name, "[eyoRadar] PERF DRIFT CLEARED: "+label(site, m.Name), ClearMessage(label(site, m.Name), b, a))
	}
	return nil
}

// Reset restarts a probe's observation on every node (a heavier page is now
// the norm, a regression is accepted). An open warning is cleared with who
// reset it, so the channel that got it learns why it stopped.
func (t *Tracker) Reset(monitor, by string) error {
	all, err := t.st.MonitorBaselines(monitor)
	if err != nil {
		return err
	}
	for _, b := range all {
		if b.Drifting {
			t.notify.NotifyPerf(monitor, "[eyoRadar] PERF DRIFT CLEARED: "+label(b.Site, monitor),
				label(b.Site, monitor)+" — reference reset by "+by+", learned again from now")
		}
	}
	if err := t.st.ResetMonitorBaselines(monitor, t.now(), by); err != nil {
		return err
	}
	// The lab vitals' references go with it: one reset, one learning period.
	states, err := t.st.MonitorVitalsStates(monitor)
	if err != nil {
		return err
	}
	for _, v := range states {
		for _, k := range v.Alerts {
			t.notify.NotifyPerf(monitor, "[eyoRadar] CLEARED: "+label(v.Site, monitor),
				label(v.Site, monitor)+" — "+k+": reference reset by "+by+", learned again from now")
		}
		if err := t.st.StartVitalsObservation(v.Site, monitor, v.Profile, v.Signature, t.now(), by); err != nil {
			return err
		}
	}
	return nil
}
