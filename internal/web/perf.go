package web

import (
	"fmt"
	"html/template"
	"log/slog"
	"sort"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/perf"
	"eyoradar/internal/store"
)

// perfPhase is one slice of a timing measurement, in stacking order (bottom
// first). Colors are a categorical set validated with the dataviz skill on the
// panel surface (#181b1f), adjacent pairs in this order: worst CVD ΔE 13.2,
// worst normal-vision ΔE 19.3, all >= 3:1. Green, orange and red are left out
// on purpose — they mean up / warning / down everywhere else in the UI.
type perfPhase struct {
	Name  string
	Color string
	get   func(store.TimingRow) time.Duration
}

var perfPhases = []perfPhase{
	{"DNS", "#9085e9", func(t store.TimingRow) time.Duration { return t.DNS }},
	{"Connect", "#199e70", func(t store.TimingRow) time.Duration { return t.Connect }},
	{"TLS", "#3987e5", func(t store.TimingRow) time.Duration { return t.TLS }},
	{"Server", "#d55181", func(t store.TimingRow) time.Duration { return t.Server }},
	{"Transfer", "#c98500", func(t store.TimingRow) time.Duration { return t.Transfer }},
}

// PerfView is one node's web-performance section on a detail page.
type PerfView struct {
	Samples int           // successful measurements in the window
	Failed  int           // measurements that could not complete
	Chart   template.HTML // stacked phases over time
	Phases  []PerfRow     // per phase, then the total
	Last    *PerfLast
	Ref     *PerfRef // the drift reference on this node, nil before the first sample is tracked
}

// PerfRow is one phase's distribution over the window.
type PerfRow struct {
	Name, Color string // Color empty on the total row
	P50, P95    string
	Base        string // the learned reference's median ("" while observing)
}

// PerfRef is a node's drift reference and, on the judged node, the verdict.
type PerfRef struct {
	Observing bool
	Since     time.Time
	Progress  string // "3h of 24h · 12 measurements"
	Computed  time.Time
	Samples   int
	Cache     string
	ResetBy   string
	Judge     bool // this node's server time is the one judged (closest node)
	JudgeSite string
	Drifting  bool
	Server    string // the reference server time
	Now       string // median server time over the recent window ("" when too few samples)
	Drift     string // "+38%"
	Over      bool   // the drift is past the trigger
	Trigger   string // the drift that alerts, absolute
	Recent    string // "2h"
}

// DriftView is a probe's drift threshold, shown (and tunable) on its page.
type DriftView struct {
	Monitor  string
	Pct      int
	Source   string // "default", "group clients/globex", "this probe"
	By       string
	At       time.Time
	Group    string // the probe's group selector, "" when it has none
	ProbePct int    // the probe's own value, 0 when it inherits
	GroupPct int    // its group's value, 0 when unset
	Default  int
	// What the explanation box spells out: the live parameters and how this
	// probe measures.
	Params    perf.Params
	Interval  string // the timings interval, "15m"
	CacheBust bool
	Judge     string // the judged node, "" until a reference is learned
	Timings   bool   // the probe has timings (the server-time explanation applies)
}

// PerfLast describes the newest measurement.
type PerfLast struct {
	Time      time.Time
	Status    int
	Proto     string
	Size      string
	Redirects int
	Cache     string
	Error     string
}

// perfView loads a (site, monitor)'s timings over the window; nil when the probe
// has none there (timings disabled, or not yet measured).
func (s *Server) perfView(site, monitor string, win chartWindow) *PerfView {
	now := time.Now()
	rows, err := s.st.TimingsSince(site, monitor, now.Add(-win.Dur))
	if err != nil {
		slog.Error("loading timings", "site", site, "monitor", monitor, "error", err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	pv := &PerfView{}
	var ok []store.TimingRow
	for _, r := range rows {
		if r.Status == 0 {
			pv.Failed++
			continue
		}
		ok = append(ok, r)
	}
	pv.Samples = len(ok)
	last := rows[len(rows)-1]
	pv.Last = &PerfLast{Time: last.Time, Status: last.Status, Proto: last.Proto,
		Size: fmtBytes(last.Bytes), Redirects: last.Redirects, Cache: last.Cache, Error: last.Error}
	if len(ok) == 0 {
		return pv
	}
	for _, ph := range perfPhases {
		p50, p95 := percentiles(ok, ph.get)
		pv.Phases = append(pv.Phases, PerfRow{Name: ph.Name, Color: ph.Color, P50: fmtPhase(p50), P95: fmtPhase(p95)})
	}
	p50, p95 := percentiles(ok, func(t store.TimingRow) time.Duration { return t.Total })
	pv.Phases = append(pv.Phases, PerfRow{Name: "Total", P50: fmtPhase(p50), P95: fmtPhase(p95)})
	pv.Chart = perfChart("perf-"+site, ok, now.Add(-win.Dur), now, win.Dur)
	s.addPerfRef(pv, site, monitor, now)
	return pv
}

// addPerfRef attaches the node's drift reference and, on the judged node, the
// current verdict — computed exactly as the hub's tracker does.
func (s *Server) addPerfRef(pv *PerfView, site, monitor string, now time.Time) {
	b, ok, err := s.st.GetBaseline(site, monitor)
	if err != nil || !ok {
		return
	}
	p, _ := perf.LoadParams(s.st)
	ref := &PerfRef{Since: b.StartedAt, ResetBy: b.ResetBy, Recent: shortDur(p.Recent)}
	pv.Ref = ref
	if b.Observing() {
		ref.Observing = true
		n := 0
		if rows, err := s.st.TimingsSince(site, monitor, b.StartedAt); err == nil {
			for _, r := range rows {
				if r.Status != 0 {
					n++
				}
			}
		}
		ref.Progress = fmt.Sprintf("%s of %s · %d measurement%s", shortDur(now.Sub(b.StartedAt)), shortDur(p.Observation), n, plural(n))
		return
	}
	ref.Computed, ref.Samples, ref.Cache, ref.Drifting = b.ComputedAt, b.Samples, b.CacheClass, b.Drifting
	ref.Server = fmtPhase(b.Server)
	bases := []time.Duration{b.DNS, b.Connect, b.TLS, b.Server, b.Transfer, b.Total}
	for i := range pv.Phases {
		if i < len(bases) {
			pv.Phases[i].Base = fmtPhase(bases[i])
		}
	}
	all, err := s.st.MonitorBaselines(monitor)
	if err != nil {
		return
	}
	ref.JudgeSite, _ = perf.Judge(all)
	ref.Judge = ref.JudgeSite == site
	if !ref.Judge {
		return
	}
	m, ok := monitorNamed(s.conf(), monitor)
	if !ok {
		return
	}
	th, err := perf.ThresholdFor(s.st, p, m)
	if err != nil {
		return
	}
	recent, err := s.st.TimingsSince(site, monitor, now.Add(-p.Recent))
	if err != nil {
		return
	}
	a, judged := perf.Assess(p, b, recent, th.Pct, b.Drifting)
	ref.Trigger = "+" + fmtPhase(a.Trigger)
	if judged {
		ref.Now = fmtPhase(a.Current)
		ref.Drift = fmt.Sprintf("%+.0f%%", a.DriftPct(b))
		ref.Over = a.Delta > a.Trigger
	}
}

// driftView resolves the probe's threshold for its page; CanEdit is set by the
// handler, which knows the viewer.
func (s *Server) driftView(monitor string) *DriftView {
	m, ok := monitorNamed(s.conf(), monitor)
	if !ok || (m.Timings == 0 && m.Vitals == 0) {
		return nil
	}
	p, _ := perf.LoadParams(s.st)
	th, err := perf.ThresholdFor(s.st, p, m)
	if err != nil {
		return nil
	}
	dv := &DriftView{Monitor: m.Name, Pct: th.Pct, By: th.UpdatedBy, At: th.UpdatedAt, Default: p.DefaultDrift,
		Group: config.GroupSelector(m.Category, m.Group), Params: p, Interval: fmtParamDur(m.Timings.D()),
		CacheBust: m.CacheBust, Timings: m.Timings != 0}
	if all, err := s.st.MonitorBaselines(m.Name); err == nil {
		dv.Judge, _ = perf.Judge(all)
	}
	switch th.Scope {
	case "probe":
		dv.Source, dv.ProbePct = "this probe", th.Pct
	case "group":
		dv.Source = "group " + th.Key
	default:
		dv.Source = "default"
	}
	if dv.Group != "" {
		if d, ok, _ := s.st.GetPerfDrift("group", dv.Group); ok {
			dv.GroupPct = d.Pct
		}
	}
	return dv
}

func monitorNamed(cfg *config.Config, name string) (config.Monitor, bool) {
	for _, m := range cfg.Monitors {
		if m.Name == name {
			return m, true
		}
	}
	return config.Monitor{}, false
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// shortDur renders a span coarsely: "3h", "45m", "2d".
func shortDur(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
}

// percentiles returns the nearest-rank p50 and p95 of one phase.
func percentiles(rows []store.TimingRow, get func(store.TimingRow) time.Duration) (time.Duration, time.Duration) {
	v := make([]time.Duration, len(rows))
	for i, r := range rows {
		v[i] = get(r)
	}
	sort.Slice(v, func(a, b int) bool { return v[a] < v[b] })
	at := func(p float64) time.Duration { return v[int(p*float64(len(v)-1)+0.5)] }
	return at(.50), at(.95)
}

// fmtPhase renders a phase duration: sub-10ms values keep a decimal (a DNS
// answer from cache is 0.4ms, not "0ms").
func fmtPhase(d time.Duration) string {
	ms := float64(d) / float64(time.Millisecond)
	switch {
	case ms >= 1000:
		return fmt.Sprintf("%.2fs", ms/1000)
	case ms >= 10:
		return fmt.Sprintf("%.0fms", ms)
	default:
		return fmt.Sprintf("%.1fms", ms)
	}
}

func fmtBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// perfBucket averages the phases of the samples falling in one time slot.
type perfBucket struct {
	start, end time.Time
	n          int
	sum        [5]time.Duration
}

// perfChart is the phases as stacked areas over [start, end]. Samples are
// averaged per slot (~150 slots at most; a 24h window at 15 minutes plots each
// sample) — means, not medians, so the stack adds up to the mean total.
func perfChart(id string, rows []store.TimingRow, start, end time.Time, dur time.Duration) template.HTML {
	slots := 150
	if n := int(dur / (5 * time.Minute)); n < slots {
		slots = n // never finer than the shortest timings interval allows
	}
	if slots < 2 || end.Sub(start) <= 0 {
		return ""
	}
	step := end.Sub(start) / time.Duration(slots)
	var buckets []perfBucket
	for _, r := range rows {
		i := int(r.Time.Sub(start) / step)
		if i < 0 || i >= slots {
			continue
		}
		if len(buckets) == 0 || buckets[len(buckets)-1].start != start.Add(time.Duration(i)*step) {
			buckets = append(buckets, perfBucket{start: start.Add(time.Duration(i) * step), end: start.Add(time.Duration(i+1) * step)})
		}
		b := &buckets[len(buckets)-1]
		b.n++
		for p, ph := range perfPhases {
			b.sum[p] += ph.get(r)
		}
	}
	if len(buckets) < 2 {
		return ""
	}
	c := chartSpec{ID: id, Label: "page load time by phase over time", Kind: "stack", Unit: "ms",
		Start: start.UnixMilli(), End: end.UnixMilli(), Height: 150, Legend: "none"}
	for p, ph := range perfPhases {
		cs := chartSeries{Name: ph.Name, Color: ph.Color, Points: make([][2]float64, 0, len(buckets))}
		for _, bk := range buckets {
			avg := float64(bk.sum[p]) / float64(bk.n) / float64(time.Millisecond)
			cs.Points = append(cs.Points, [2]float64{unixMs(bk.start.Add(bk.end.Sub(bk.start) / 2)), avg})
		}
		c.Series = append(c.Series, cs)
	}
	for _, bk := range buckets {
		if bk.n > 1 {
			c.note(bk.start.Add(bk.end.Sub(bk.start)/2), fmt.Sprintf("mean of %d measurements", bk.n))
		}
	}
	return c.html()
}
