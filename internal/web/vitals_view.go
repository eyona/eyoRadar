package web

import (
	"fmt"
	"html/template"
	"time"

	"eyoradar/internal/perf"
	"eyoradar/internal/store"
)

// VitalsView is a probe's Core Web Vitals section: the lab worker's runs over
// the window, the reference and the open warnings, and the explanation.
type VitalsView struct {
	Site, Profile string
	Every         string // the probe's vitals interval
	Samples       int
	Failed        int
	Last          *store.VitalsRow
	Tiles         []VitalsTile
	Chart         template.HTML
	// Reference and verdict.
	Observing  bool
	Progress   string
	Since      time.Time
	Computed   time.Time
	RefSamples int
	RefLCP     string
	RefCLS     string
	RefWeight  string
	RefNoDims  int
	RefRating  string    // Google's verdict on the reference LCP
	Reported   time.Time // when the baseline message went out; zero = not yet
	Open       []string  // open warning kinds, readable
	LCPTrigger string
	CLSLimit   string
	WTrigger   string
	Pct        int
	Params     perf.Params
	Recent     string
	MinSamples int
}

// VitalsTile is one headline figure, coloured by Google's bands.
type VitalsTile struct {
	Title, Value, Sub string
	Level             string // good | degraded | bad | none (the uptime-tile classes)
}

func lcpLevel(d time.Duration) string {
	switch {
	case d <= 0:
		return "none"
	case d <= perf.LCPGood:
		return "good"
	case d <= perf.LCPPoor:
		return "degraded"
	}
	return "bad"
}

func clsLevel(v float64) string {
	switch {
	case v <= perf.CLSGood:
		return "good"
	case v <= perf.CLSPoor:
		return "degraded"
	}
	return "bad"
}

var vitalsKinds = map[string]string{
	perf.VitalsLCP: "LCP drift", perf.VitalsCLS: "CLS", perf.VitalsWeight: "page weight",
	perf.VitalsNoDims: "images without dimensions",
}

// vitalsView builds the section for a probe with vitals; nil when the probe has
// none or nothing was ever reported.
func (s *Server) vitalsView(monitor string, win chartWindow) *VitalsView {
	m, ok := monitorNamed(s.conf(), monitor)
	if !ok || m.Vitals == 0 {
		return nil
	}
	latest, found, err := s.st.LatestVitals(monitor)
	if err != nil {
		return nil
	}
	p, _ := perf.LoadParams(s.st)
	vv := &VitalsView{Profile: "mobile", Every: fmtParamDur(m.Vitals.D()), Params: p}
	if !found {
		return vv // enabled, but no worker has reported yet: the section says so
	}
	vv.Site, vv.Profile = latest.Site, latest.Profile
	now := time.Now()
	rows, err := s.st.VitalsSince(vv.Site, monitor, vv.Profile, now.Add(-win.Dur))
	if err != nil {
		return vv
	}
	var ok2 []store.VitalsRow
	for _, r := range rows {
		if r.Error != "" || r.LCP <= 0 {
			vv.Failed++
			continue
		}
		ok2 = append(ok2, r)
	}
	vv.Samples = len(ok2)
	last := latest
	vv.Last = &last
	if last.Error == "" {
		vv.Tiles = []VitalsTile{
			{Title: "LCP", Value: fmtPhase(last.LCP), Sub: "largest contentful paint", Level: lcpLevel(last.LCP)},
			{Title: "CLS", Value: fmt.Sprintf("%.3f", last.CLS), Sub: "cumulative layout shift", Level: clsLevel(last.CLS)},
			{Title: "FCP", Value: fmtPhase(last.FCP), Sub: "first contentful paint", Level: "none"},
			{Title: "Page weight", Value: fmtBytes(last.PageBytes), Sub: fmt.Sprintf("%d requests · images %s", last.Requests, fmtBytes(last.ImageBytes)), Level: "none"},
		}
		lvl := "good"
		if last.NoDims > 0 {
			lvl = "degraded"
		}
		vv.Tiles = append(vv.Tiles, VitalsTile{Title: "Images w/o size", Value: fmt.Sprint(last.NoDims), Sub: "no width/height: layout-shift risk", Level: lvl})
	}
	vv.Chart = vitalsChart(ok2, now.Add(-win.Dur), now)

	st, ok, err := s.st.GetVitalsState(vv.Site, monitor, vv.Profile)
	if err != nil || !ok {
		return vv
	}
	every := m.Vitals.D()
	vv.Since = st.StartedAt
	vv.Recent = fmt.Sprintf("%d runs (within %s)", max(p.MinRecent, 3), shortDur(perf.VitalsLookback(p, every)))
	if st.Observing() {
		vv.Observing = true
		n := 0
		if all, err := s.st.VitalsSince(vv.Site, monitor, vv.Profile, st.StartedAt); err == nil {
			for _, r := range all {
				if r.Error == "" && r.LCP > 0 {
					n++
				}
			}
		}
		// Both must be met: the time, and enough good runs — failed runs
		// (a page down, the worker down) do not count, and stretch the learning.
		vv.Progress = fmt.Sprintf("%s of %s · %d of %d runs", shortDur(min(now.Sub(st.StartedAt), p.Observation)),
			shortDur(p.Observation), n, perf.VitalsMinSamples(p, every))
		return vv
	}
	if st.Samples == 0 {
		return vv // a reference without runs is no reference
	}
	vv.Computed, vv.RefSamples, vv.Reported = st.ComputedAt, st.Samples, st.ReportedAt
	vv.RefRating = perf.Rating(float64(st.LCP), float64(perf.LCPGood), float64(perf.LCPPoor))
	vv.RefLCP, vv.RefCLS, vv.RefWeight, vv.RefNoDims = fmtPhase(st.LCP), fmt.Sprintf("%.3f", st.CLS), fmtBytes(st.PageBytes), st.NoDims
	for _, k := range st.Alerts {
		vv.Open = append(vv.Open, vitalsKinds[k])
	}
	th, err := perf.ThresholdFor(s.st, p, m)
	if err == nil {
		vv.Pct = th.Pct
		rows, _ := s.st.VitalsSince(vv.Site, monitor, vv.Profile, now.Add(-perf.VitalsLookback(p, every)))
		v := perf.AssessVitals(p, every, st, perf.RecentVitals(p, rows), th.Pct)
		vv.LCPTrigger, vv.CLSLimit, vv.WTrigger = "+"+fmtPhase(v.LCPTrigger), fmt.Sprintf("%.3f", v.CLSLimit), "+"+fmtBytes(v.WeightTrigger)
	}
	return vv
}

// vitalsChart is the LCP of each run over the window, against Google's good
// (2.5s) and poor (4s) lines.
func vitalsChart(rows []store.VitalsRow, start, end time.Time) template.HTML {
	if len(rows) < 2 {
		return ""
	}
	c := chartSpec{ID: "vitals", Label: "LCP per lab run over time", Kind: "line", Unit: "ms",
		Start: start.UnixMilli(), End: end.UnixMilli(), Height: 140, Legend: "none", Marks: true,
		MinMax: float64(perf.LCPPoor/time.Millisecond) * 1.1,
		Thresholds: []chartThreshold{
			{Value: float64(perf.LCPGood / time.Millisecond), Color: "#8b8b95", Label: "good"},
			{Value: float64(perf.LCPPoor / time.Millisecond), Color: "#ff6a5c", Label: "poor"},
		}}
	cs := chartSeries{Name: "LCP", Color: "#6e9fff", Points: make([][2]float64, 0, len(rows))}
	for _, r := range rows {
		cs.Points = append(cs.Points, [2]float64{unixMs(r.Time), float64(r.LCP / time.Millisecond)})
		c.note(r.Time, fmt.Sprintf("CLS %.3f · %s", r.CLS, fmtBytes(r.PageBytes)))
	}
	c.Series = []chartSeries{cs}
	return c.html()
}
