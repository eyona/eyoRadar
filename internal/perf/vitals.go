package perf

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// Core Web Vitals reported by the external lab worker get the same treatment
// as the server time: a reference learned over the observation, then warnings
// on what moved — and on what a release typically breaks: a heavy unoptimised
// image (page weight, LCP) or an image without dimensions (CLS).
const (
	VitalsLCP    = "lcp"    // LCP drifted past the probe's drift percentage
	VitalsCLS    = "cls"    // CLS left Google's "good" band (0.1) or rose by 0.05
	VitalsWeight = "weight" // page weight drifted past the drift percentage
	VitalsNoDims = "nodims" // more images without width/height than the reference
)

// Google's thresholds (web.dev/vitals): good / poor.
const (
	LCPGood, LCPPoor = 2500 * time.Millisecond, 4000 * time.Millisecond
	CLSGood, CLSPoor = 0.1, 0.25
	// Floors under which a drift is noise whatever the percentage.
	lcpFloor    = 250 * time.Millisecond
	weightFloor = 250 << 10
	clsStep     = 0.05
)

func okRows(rows []store.VitalsRow) []store.VitalsRow {
	var out []store.VitalsRow
	for _, r := range rows {
		if r.Error == "" && r.LCP > 0 {
			out = append(out, r)
		}
	}
	return out
}

func vq(rows []store.VitalsRow, get func(store.VitalsRow) float64, q float64) float64 {
	if len(rows) == 0 {
		return 0
	}
	v := make([]float64, len(rows))
	for i, r := range rows {
		v[i] = get(r)
	}
	sort.Float64s(v)
	return v[int(q*float64(len(v)-1)+0.5)]
}

func lcpOf(r store.VitalsRow) float64    { return float64(r.LCP) }
func clsOf(r store.VitalsRow) float64    { return r.CLS }
func weightOf(r store.VitalsRow) float64 { return float64(r.PageBytes) }
func noDimsOf(r store.VitalsRow) float64 { return float64(r.NoDims) }

// VitalsMinSamples is how many good runs a reference needs at that cadence.
func VitalsMinSamples(p Params, every time.Duration) int { return vitalsMinSamples(p, every) }

// vitalsMinSamples adapts MinSamples to an hourly cadence: 24h at 1h gives 24
// runs, so a reference needs three quarters of what the observation can hold.
func vitalsMinSamples(p Params, every time.Duration) int {
	if every <= 0 {
		return p.MinSamples
	}
	expected := int(p.Observation / every)
	return max(min(p.MinSamples, expected*3/4), 3)
}

// The current values are the medians of the last few good runs — MinRecent,
// at least three — however long they took to come: a worker running late
// measures a page every 70 min instead of 60, and a time window of three
// intervals then held two runs, too few to judge: the warnings stopped without
// a word. Runs older than VitalsLookback are too old to stand for "now".
func recentRuns(p Params) int { return max(p.MinRecent, 3) }

// VitalsLookback is how far back the recent runs may go: six intervals, so a
// worker at twice its cadence still judges, and never less than the drift window.
func VitalsLookback(p Params, every time.Duration) time.Duration {
	return max(p.Recent, 6*every)
}

// LastRuns keeps the newest n good runs of rows (oldest first), with the
// failed runs among them dropped.
func LastRuns(rows []store.VitalsRow, n int) []store.VitalsRow {
	set := okRows(rows)
	if len(set) > n {
		set = set[len(set)-n:]
	}
	return set
}

// RecentVitals is what AssessVitals judges: the last good runs within the lookback.
func RecentVitals(p Params, rows []store.VitalsRow) []store.VitalsRow {
	return LastRuns(rows, recentRuns(p))
}

// LearnVitals computes a page's reference; ok is false while too few runs.
func LearnVitals(p Params, every time.Duration, rows []store.VitalsRow) (store.VitalsState, bool) {
	set := okRows(rows)
	if len(set) < vitalsMinSamples(p, every) {
		return store.VitalsState{}, false
	}
	lcp := vq(set, lcpOf, .5)
	return store.VitalsState{
		Samples:   len(set),
		LCP:       time.Duration(lcp),
		LCPNoise:  time.Duration(vq(set, lcpOf, .9) - lcp),
		CLS:       vq(set, clsOf, .5),
		PageBytes: int64(vq(set, weightOf, .5)),
		NoDims:    int(vq(set, noDimsOf, .5)),
	}, true
}

// VitalsVerdict is the judgement of the recent runs against the reference.
type VitalsVerdict struct {
	Samples       int
	LCP           time.Duration
	LCPTrigger    time.Duration
	CLS, CLSLimit float64
	PageBytes     int64
	WeightTrigger int64
	NoDims        int // the latest run's count (deterministic, no median needed)
	NoDimsList    []string
	LargestImage  string
	LargestBytes  int64
	Open          []string // warnings that should be open now
	Judged        bool
}

// AssessVitals decides which warnings are open, with hysteresis: an open one
// clears only once back under ClearPct of what triggered it.
func AssessVitals(p Params, every time.Duration, ref store.VitalsState, recent []store.VitalsRow, pct int) VitalsVerdict {
	set := okRows(recent)
	v := VitalsVerdict{Samples: len(set)}
	v.LCPTrigger = max(time.Duration(float64(ref.LCP)*float64(pct)/100), max(2*ref.LCPNoise, lcpFloor))
	v.CLSLimit = max(CLSGood, ref.CLS+clsStep)
	v.WeightTrigger = max(int64(float64(ref.PageBytes)*float64(pct)/100), weightFloor)
	if len(set) == 0 {
		v.Open = ref.Alerts
		return v
	}
	last := set[len(set)-1]
	v.NoDims, v.NoDimsList, v.LargestImage, v.LargestBytes = last.NoDims, last.NoDimsList, last.LargestImage, last.LargestBytes
	clear := float64(p.ClearPct) / 100
	keep := func(kind string, over, stillOver bool) {
		if over || (ref.HasAlert(kind) && stillOver) {
			v.Open = append(v.Open, kind)
		}
	}
	// Images without dimensions are counted, not sampled: the latest run decides.
	keep(VitalsNoDims, last.NoDims > ref.NoDims, last.NoDims > ref.NoDims)
	if len(set) < recentRuns(p) {
		for _, k := range []string{VitalsLCP, VitalsCLS, VitalsWeight} {
			if ref.HasAlert(k) {
				v.Open = append(v.Open, k) // too few runs to judge: the state stands
			}
		}
		return v
	}
	v.Judged = true
	v.LCP = time.Duration(vq(set, lcpOf, .5))
	v.CLS = vq(set, clsOf, .5)
	v.PageBytes = int64(vq(set, weightOf, .5))
	dLCP := v.LCP - ref.LCP
	keep(VitalsLCP, dLCP > v.LCPTrigger, float64(dLCP) >= float64(v.LCPTrigger)*clear)
	keep(VitalsCLS, v.CLS > v.CLSLimit, v.CLS-ref.CLS >= (v.CLSLimit-ref.CLS)*clear)
	dW := v.PageBytes - ref.PageBytes
	keep(VitalsWeight, dW > v.WeightTrigger, float64(dW) >= float64(v.WeightTrigger)*clear)
	sort.Strings(v.Open)
	return v
}

func kb(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", n>>10)
}

func pctOf(now, ref float64) string {
	if ref <= 0 {
		return "new"
	}
	return fmt.Sprintf("%+.0f%%", 100*(now-ref)/ref)
}

// vitalsMessage is the text of a warning opening.
func vitalsMessage(kind, label string, ref store.VitalsState, v VitalsVerdict) (title, msg string) {
	switch kind {
	case VitalsLCP:
		return "LCP DRIFT", fmt.Sprintf("%s — LCP %s, %s vs baseline %s (lab, mobile)%s", label, ms(v.LCP),
			pctOf(float64(v.LCP), float64(ref.LCP)), ms(ref.LCP), heaviest(v))
	case VitalsCLS:
		return "CLS", fmt.Sprintf("%s — CLS %.3f vs baseline %.3f (good under %.1f, poor above %.2f)%s", label,
			v.CLS, ref.CLS, CLSGood, CLSPoor, noDims(v))
	case VitalsWeight:
		return "PAGE WEIGHT", fmt.Sprintf("%s — page %s, %s vs baseline %s%s", label, kb(v.PageBytes),
			pctOf(float64(v.PageBytes), float64(ref.PageBytes)), kb(ref.PageBytes), heaviest(v))
	default: // VitalsNoDims
		return "IMAGES WITHOUT DIMENSIONS", fmt.Sprintf("%s — %d image(s) without width/height (baseline %d): a layout-shift risk%s",
			label, v.NoDims, ref.NoDims, noDims(v))
	}
}

// A learned reference is announced once, in daytime at the hub: references
// started together are learned together, often at night, and a page's state of
// health is not worth waking anyone for.
const reportFrom, reportUntil = 8, 20 // local hours

func reportHour(t time.Time) bool { h := t.Local().Hour(); return h >= reportFrom && h < reportUntil }

// Rating is Google's verdict on a value: "good", "needs improvement", "poor".
func Rating(v, good, poor float64) string {
	switch {
	case v <= good:
		return "good"
	case v <= poor:
		return "needs improvement"
	}
	return "poor"
}

// vitalsBaseline announces a learned reference. Drift alerts only ever compare
// a page with itself, so a page that was already slow when learned never
// alerts: this message is where its state is said, once.
func vitalsBaseline(label string, ref store.VitalsState, v VitalsVerdict, pct int) (title, msg string) {
	lcp := Rating(float64(ref.LCP), float64(LCPGood), float64(LCPPoor))
	cls := Rating(ref.CLS, CLSGood, CLSPoor)
	var b strings.Builder
	fmt.Fprintf(&b, "%s — reference learned from %d lab runs (mobile, slow 4G): LCP %s, %s", label, ref.Samples, ms(ref.LCP), lcp)
	if lcp != "good" {
		fmt.Fprintf(&b, " (Google: good under %s, poor over %s)", ms(LCPGood), ms(LCPPoor))
	}
	fmt.Fprintf(&b, " · CLS %.3f, %s · page %s", ref.CLS, cls, kb(ref.PageBytes))
	if ref.NoDims > 0 {
		fmt.Fprintf(&b, " · %d image(s) without width/height%s", ref.NoDims, noDims(v))
	}
	b.WriteString(heaviest(v))
	fmt.Fprintf(&b, ". From now on it alerts when LCP or the page weight rise more than %d%%, CLS passes %.2f, or one more image lacks dimensions.",
		pct, max(CLSGood, ref.CLS+clsStep))
	return "VITALS BASELINE", b.String()
}

func heaviest(v VitalsVerdict) string {
	if v.LargestImage == "" {
		return ""
	}
	return fmt.Sprintf(" · heaviest image %s (%s)", v.LargestImage, kb(v.LargestBytes))
}

func noDims(v VitalsVerdict) string {
	if len(v.NoDimsList) == 0 {
		return ""
	}
	list := v.NoDimsList
	if len(list) > 3 {
		list = append(append([]string{}, list[:3]...), fmt.Sprintf("+%d more", len(v.NoDimsList)-3))
	}
	return " · " + strings.Join(list, ", ")
}

// VitalsSignature identifies what a page's vitals measure.
func VitalsSignature(url string) string { return url }

// ObserveVitals advances a page's state after a new lab result: start or
// restart its observation, freeze the reference once learned, then open or
// clear warnings, notifying on each change.
func (t *Tracker) ObserveVitals(site, profile string, m config.Monitor) error {
	now := t.now()
	p, err := LoadParams(t.st)
	if err != nil {
		return err
	}
	every := m.Vitals.D()
	label := "[" + site + "] " + m.Name
	ref, ok, err := t.st.GetVitalsState(site, m.Name, profile)
	if err != nil {
		return err
	}
	if !ok || ref.Signature != VitalsSignature(m.URL) {
		for _, k := range ref.Alerts {
			t.notify.NotifyPerf(m.Name, "[eyoRadar] CLEARED: "+label, label+" — "+k+": the measured URL changed, the reference is learned again")
		}
		return t.st.StartVitalsObservation(site, m.Name, profile, VitalsSignature(m.URL), now, "")
	}
	if ref.Observing() {
		if now.Sub(ref.StartedAt) < p.Observation {
			return nil
		}
		rows, err := t.st.VitalsSince(site, m.Name, profile, ref.StartedAt)
		if err != nil {
			return err
		}
		learned, ok := LearnVitals(p, every, rows)
		if !ok {
			return nil
		}
		learned.Site, learned.Monitor, learned.Profile, learned.ComputedAt = site, m.Name, profile, now
		return t.st.SaveVitalsReference(learned)
	}
	rows, err := t.st.VitalsSince(site, m.Name, profile, now.Add(-VitalsLookback(p, every)))
	if err != nil {
		return err
	}
	recent := RecentVitals(p, rows)
	th, err := ThresholdFor(t.st, p, m)
	if err != nil {
		return err
	}
	v := AssessVitals(p, every, ref, recent, th.Pct)
	if ref.ReportedAt.IsZero() && reportHour(now) {
		title, msg := vitalsBaseline(label, ref, v, th.Pct)
		t.notify.NotifyPerf(m.Name, "[eyoRadar] "+title+": "+label, msg)
		if err := t.st.MarkVitalsReported(site, m.Name, profile, now); err != nil {
			return err
		}
	}
	opened, cleared := diff(ref.Alerts, v.Open)
	if len(opened) == 0 && len(cleared) == 0 {
		return nil
	}
	if err := t.st.SetVitalsAlerts(site, m.Name, profile, v.Open); err != nil {
		return err
	}
	for _, k := range opened {
		title, msg := vitalsMessage(k, label, ref, v)
		t.notify.NotifyPerf(m.Name, "[eyoRadar] "+title+": "+label, msg)
	}
	for _, k := range cleared {
		title, _ := vitalsMessage(k, label, ref, v)
		t.notify.NotifyPerf(m.Name, "[eyoRadar] "+title+" CLEARED: "+label, label+" — back within its reference")
	}
	return nil
}

func diff(before, after []string) (opened, cleared []string) {
	has := func(list []string, s string) bool {
		for _, v := range list {
			if v == s {
				return true
			}
		}
		return false
	}
	for _, a := range after {
		if !has(before, a) {
			opened = append(opened, a)
		}
	}
	for _, b := range before {
		if !has(after, b) {
			cleared = append(cleared, b)
		}
	}
	return opened, cleared
}
