package perf

import (
	"sort"
	"time"

	"eyoradar/internal/store"
)

// Lab workers measure one page at a time, three loads each: a light page
// costs 15 s, a heavy one 4 min (7.9 MB over slow 4G). A worker's capacity is
// therefore its hour, and the pages are shared between workers by their cost.
// A page stays with its worker: the 4x CPU slowdown is relative to that
// machine, so moving a page restarts its reference elsewhere.
const (
	// WorkerAlive: a worker polls every minute; quiet longer, it is late.
	WorkerAlive = 10 * time.Minute
	// WorkerGone: quiet this long, its pages go to the others (and learn anew).
	// Long enough that a restart or a redeploy never moves anything.
	WorkerGone = 2 * time.Hour
	// DefaultPageCost is a page's cost until its worker reports one: the mean
	// over a client's pages, 2026-10-08.
	DefaultPageCost = 105 * time.Second
	// LateFactor: a page waiting more than this many intervals is late.
	LateFactor = 2
)

// LabPage is a page with vitals, as the assignment sees it.
type LabPage struct {
	Monitor  string
	Every    time.Duration
	Cost     time.Duration        // mean time a measurement takes; 0 = unknown
	Assigned string               // current worker, "" if none
	LastBy   map[string]time.Time // last measurement per worker
}

func (p LabPage) cost() time.Duration {
	if p.Cost > 0 {
		return p.Cost
	}
	return DefaultPageCost
}

// Load is the share of a worker's time a page takes: 4 min every hour is 0.067.
func (p LabPage) Load() float64 {
	if p.Every <= 0 {
		return 0
	}
	return float64(p.cost()) / float64(p.Every)
}

// Assign gives every page a worker, keeping each where it is unless its worker
// is gone. A page without one goes, by preference, to a live worker that has
// measured it before (its reference is there), else to the least loaded live
// worker. It returns the changes; with no live worker, nothing moves.
func Assign(pages []LabPage, workers []store.LabWorker, now time.Time) []store.VitalsAssignment {
	alive, seen := map[string]bool{}, map[string]time.Time{}
	var live []string
	for _, w := range workers {
		seen[w.Name] = w.LastSeen
		if now.Sub(w.LastSeen) <= WorkerAlive {
			alive[w.Name] = true
			live = append(live, w.Name)
		}
	}
	sort.Strings(live)
	gone := func(name string) bool {
		at, ok := seen[name]
		return !ok || now.Sub(at) > WorkerGone
	}
	load := map[string]float64{}
	sorted := append([]LabPage(nil), pages...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Monitor < sorted[j].Monitor })
	var todo []LabPage
	for _, p := range sorted {
		if p.Assigned != "" && !gone(p.Assigned) {
			load[p.Assigned] += p.Load()
			continue
		}
		todo = append(todo, p)
	}
	if len(live) == 0 {
		return nil
	}
	// The heaviest first, so the least-loaded choice balances well.
	sort.SliceStable(todo, func(i, j int) bool { return todo[i].Load() > todo[j].Load() })
	var out []store.VitalsAssignment
	for _, p := range todo {
		to, reason := "", ""
		var latest time.Time
		for w, at := range p.LastBy {
			if alive[w] && at.After(latest) {
				to, latest, reason = w, at, "measured it before"
			}
		}
		if to == "" {
			to = live[0]
			for _, w := range live[1:] {
				if load[w] < load[to] {
					to = w
				}
			}
			reason = "least loaded"
		}
		if p.Assigned != "" {
			reason = p.Assigned + " gone, " + reason
		}
		load[to] += p.Load()
		out = append(out, store.VitalsAssignment{Monitor: p.Monitor, Worker: to, At: now, Reason: reason})
	}
	return out
}

// MeanCost is the mean time of a page's recent measurements by a worker; 0
// when it never reported one.
func MeanCost(runs []store.VitalsRun, worker string) time.Duration {
	var sum time.Duration
	n := 0
	for _, r := range runs {
		if r.Site == worker && r.Took > 0 {
			sum += r.Took
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / time.Duration(n)
}

// TypicalGap is the median time between a worker's measurements of a page:
// the interval it really gets. 0 with fewer than two.
func TypicalGap(runs []store.VitalsRun, worker string) time.Duration {
	var gaps []time.Duration
	var prev time.Time
	for _, r := range runs {
		if r.Site != worker {
			continue
		}
		if !prev.IsZero() {
			gaps = append(gaps, r.At.Sub(prev))
		}
		prev = r.At
	}
	if len(gaps) == 0 {
		return 0
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	return gaps[len(gaps)/2]
}
