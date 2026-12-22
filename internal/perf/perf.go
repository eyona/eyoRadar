// Package perf turns web-performance timings into a drift signal: each probe
// learns its own reference over a 24h observation, then the server time of its
// closest node is compared to it, and a drift beyond a percentage — the
// client's to tune — raises a warning. No absolute value to invent: what is
// "slow" is what is slower than this site usually is.
package perf

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"eyoradar/internal/store"
)

// Params tunes the drift detection; admins edit them in /admin/perf. The zero
// value of a field means "the default" (see Defaults).
type Params struct {
	// DefaultDrift is the drift percentage alerting when none is tuned for the
	// probe or its group.
	DefaultDrift int
	// Observation is how long a reference is learned before it is frozen; a
	// full day holds peak and quiet hours alike.
	Observation time.Duration
	// MinSamples is the fewest same-cache measurements a reference takes; the
	// observation goes on until it has them.
	MinSamples int
	// Recent is the window the current value is the median of: a single slow
	// page never alerts, a regression that lasts does.
	Recent time.Duration
	// MinRecent is the fewest recent measurements a verdict needs.
	MinRecent int
	// MinFloor is the smallest absolute drift that may alert: on a 4ms cached
	// page, 20% is noise. The floor is also never under twice the noise
	// measured during the observation.
	MinFloor time.Duration
	// ClearPct is the hysteresis: a warning clears once the drift falls under
	// this percentage of what triggered it, so a value hovering at the
	// threshold does not flap.
	ClearPct int
}

// Defaults are the values a fresh install runs with, calibrated on the first
// day of real timings (no day/night effect, p90 within 10% of the median).
func Defaults() Params {
	return Params{
		DefaultDrift: 20,
		Observation:  24 * time.Hour,
		MinSamples:   20,
		Recent:       2 * time.Hour,
		MinRecent:    3,
		MinFloor:     10 * time.Millisecond,
		ClearPct:     80,
	}
}

// WithDefaults fills every unset field from Defaults.
func (p Params) WithDefaults() Params {
	d := Defaults()
	if p.DefaultDrift <= 0 {
		p.DefaultDrift = d.DefaultDrift
	}
	if p.Observation <= 0 {
		p.Observation = d.Observation
	}
	if p.MinSamples <= 0 {
		p.MinSamples = d.MinSamples
	}
	if p.Recent <= 0 {
		p.Recent = d.Recent
	}
	if p.MinRecent <= 0 {
		p.MinRecent = d.MinRecent
	}
	if p.MinFloor < 0 { // unset; 0 is a valid floor (the noise alone then bounds it)
		p.MinFloor = d.MinFloor
	}
	if p.ClearPct <= 0 {
		p.ClearPct = d.ClearPct
	}
	return p
}

// Validate bounds every field to a range that keeps the detection meaningful.
func (p Params) Validate() error {
	switch {
	case p.DefaultDrift < 1 || p.DefaultDrift > 500:
		return fmt.Errorf("default drift %d%%: must be between 1 and 500", p.DefaultDrift)
	case p.Observation < time.Hour || p.Observation > 14*24*time.Hour:
		return fmt.Errorf("observation %s: must be between 1h and 14 days", p.Observation)
	case p.MinSamples < 3 || p.MinSamples > 10000:
		return fmt.Errorf("minimum samples %d: must be between 3 and 10000", p.MinSamples)
	case p.Recent < 15*time.Minute || p.Recent > 7*24*time.Hour:
		return fmt.Errorf("recent window %s: must be between 15m and 7 days", p.Recent)
	case p.MinRecent < 1 || p.MinRecent > 1000:
		return fmt.Errorf("minimum recent samples %d: must be between 1 and 1000", p.MinRecent)
	case p.MinFloor < 0 || p.MinFloor > 10*time.Second:
		return fmt.Errorf("minimum floor %s: must be between 0 and 10s", p.MinFloor)
	case p.ClearPct < 10 || p.ClearPct > 100:
		return fmt.Errorf("clear at %d%%: must be between 10 and 100", p.ClearPct)
	}
	return nil
}

var ageRE = regexp.MustCompile(`(^|;\s*)Age:\s*\d+`)

// CacheClass is the cache state of a measurement, without the ever-changing
// Age: two samples of the same class went through the same layers.
func CacheClass(cache string) string {
	c := ageRE.ReplaceAllString(cache, "")
	return strings.Trim(strings.TrimSpace(c), "; ")
}

// usable keeps the successful measurements of one cache class ("" = any).
func usable(rows []store.TimingRow, class string, any bool) []store.TimingRow {
	var out []store.TimingRow
	for _, r := range rows {
		if r.Status != 0 && r.Error == "" && (any || CacheClass(r.Cache) == class) {
			out = append(out, r)
		}
	}
	return out
}

func quantile(rows []store.TimingRow, get func(store.TimingRow) time.Duration, q float64) time.Duration {
	if len(rows) == 0 {
		return 0
	}
	v := make([]time.Duration, len(rows))
	for i, r := range rows {
		v[i] = get(r)
	}
	sort.Slice(v, func(a, b int) bool { return v[a] < v[b] })
	return v[int(q*float64(len(v)-1)+0.5)]
}

func median(rows []store.TimingRow, get func(store.TimingRow) time.Duration) time.Duration {
	return quantile(rows, get, .5)
}

// Learn computes the reference from the observation's measurements: medians of
// every phase over the dominant cache class (a reference mixing HITs and MISSes
// has no stable median), and the server time's own noise (p90 - p50). ok is
// false while there are fewer than p.MinSamples of that class.
func Learn(p Params, rows []store.TimingRow) (b store.PerfBaseline, ok bool) {
	count := map[string]int{}
	for _, r := range usable(rows, "", true) {
		count[CacheClass(r.Cache)]++
	}
	var class string
	for c, n := range count { // most frequent; ties broken by name for determinism
		if n > count[class] || (n == count[class] && c < class) {
			class = c
		}
	}
	set := usable(rows, class, false)
	if len(set) < p.MinSamples {
		return b, false
	}
	b.Samples, b.CacheClass = len(set), class
	b.DNS = median(set, func(t store.TimingRow) time.Duration { return t.DNS })
	b.Connect = median(set, func(t store.TimingRow) time.Duration { return t.Connect })
	b.TLS = median(set, func(t store.TimingRow) time.Duration { return t.TLS })
	b.Server = median(set, func(t store.TimingRow) time.Duration { return t.Server })
	b.Transfer = median(set, func(t store.TimingRow) time.Duration { return t.Transfer })
	b.Total = median(set, func(t store.TimingRow) time.Duration { return t.Total })
	b.ServerNoise = quantile(set, func(t store.TimingRow) time.Duration { return t.Server }, .9) - b.Server
	return b, true
}

// Assessment compares the recent server time to the reference.
type Assessment struct {
	Samples  int           // recent measurements of the reference's cache class
	Current  time.Duration // their median server time
	Delta    time.Duration // Current - reference
	Pct      int           // drift percentage alerting
	Trigger  time.Duration // the drift that alerts: Pct of the reference, never under the floor
	Floor    time.Duration // 2 x the reference's noise, at least Params.MinFloor
	Drifting bool
}

// DriftPct is Delta as a percentage of the reference.
func (a Assessment) DriftPct(b store.PerfBaseline) float64 {
	if b.Server <= 0 {
		return 0
	}
	return 100 * float64(a.Delta) / float64(b.Server)
}

// Assess judges the recent measurements against the reference. wasDrifting
// applies the hysteresis; ok is false when there are too few recent samples
// to judge (the previous state then stands).
func Assess(p Params, b store.PerfBaseline, recent []store.TimingRow, pct int, wasDrifting bool) (a Assessment, ok bool) {
	set := usable(recent, b.CacheClass, false)
	a.Samples, a.Pct = len(set), pct
	a.Floor = max(2*b.ServerNoise, p.MinFloor)
	a.Trigger = max(time.Duration(float64(b.Server)*float64(pct)/100), a.Floor)
	if len(set) < p.MinRecent {
		a.Drifting = wasDrifting
		return a, false
	}
	a.Current = median(set, func(t store.TimingRow) time.Duration { return t.Server })
	a.Delta = a.Current - b.Server
	if wasDrifting {
		a.Drifting = a.Delta >= time.Duration(float64(a.Trigger)*float64(p.ClearPct)/100)
	} else {
		a.Drifting = a.Delta > a.Trigger
	}
	return a, true
}

// Judge picks the node a probe's drift is judged from: the one closest to the
// site (shortest reference connect time). Far nodes measure mostly the network
// — 174ms of a 263ms server time from Canada — so a backend regression drowns
// there; judging one node also means one warning, not one per node.
func Judge(baselines []store.PerfBaseline) (site string, ok bool) {
	var best *store.PerfBaseline
	for i := range baselines {
		b := &baselines[i]
		if b.Observing() {
			continue
		}
		if best == nil || b.Connect < best.Connect || (b.Connect == best.Connect && b.Site < best.Site) {
			best = b
		}
	}
	if best == nil {
		return "", false
	}
	return best.Site, true
}

// Signature identifies what a probe's timings measure: a change (another URL,
// cache_bust toggled) makes the old reference meaningless.
func Signature(url string, cacheBust bool) string {
	return fmt.Sprintf("%s|bust=%t", url, cacheBust)
}

func ms(d time.Duration) string {
	v := float64(d) / float64(time.Millisecond)
	if v >= 1000 {
		return fmt.Sprintf("%.2fs", v/1000)
	}
	if v >= 10 {
		return fmt.Sprintf("%.0fms", v)
	}
	return fmt.Sprintf("%.1fms", v)
}

// DriftMessage is the text of a drift warning.
func DriftMessage(label string, b store.PerfBaseline, a Assessment) string {
	return fmt.Sprintf("%s — server time %s, %+.0f%% vs baseline %s (alerts above +%d%%, at least +%s)",
		label, ms(a.Current), a.DriftPct(b), ms(b.Server), a.Pct, ms(a.Trigger))
}

// ClearMessage is the text of a drift warning clearing.
func ClearMessage(label string, b store.PerfBaseline, a Assessment) string {
	return fmt.Sprintf("%s — server time back to %s (baseline %s)", label, ms(a.Current), ms(b.Server))
}
