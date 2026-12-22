package perf

import (
	"testing"
	"time"

	"eyoradar/internal/store"
)

func TestAssignSharesPagesAndKeepsThem(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	seen := func(name string, ago time.Duration) store.LabWorker {
		return store.LabWorker{Name: name, LastSeen: now.Add(-ago)}
	}
	page := func(name string, cost time.Duration, assigned string) LabPage {
		return LabPage{Monitor: name, Every: time.Hour, Cost: cost, Assigned: assigned}
	}
	got := func(as []store.VitalsAssignment) map[string]string {
		m := map[string]string{}
		for _, a := range as {
			m[a.Monitor] = a.Worker
		}
		return m
	}

	// Two fresh workers, four pages: the heavy ones are split, then the light ones balance.
	pages := []LabPage{page("a", 4*time.Minute, ""), page("b", 4*time.Minute, ""), page("c", 30*time.Second, ""), page("d", 30*time.Second, "")}
	as := got(Assign(pages, []store.LabWorker{seen("lab", 0), seen("lab2", 0)}, now))
	if as["a"] == as["b"] || as["c"] == as["d"] || len(as) != 4 {
		t.Errorf("unbalanced: %v", as)
	}

	// Assigned pages stay put, even while their worker is quiet for an hour (a redeploy).
	pages = []LabPage{page("a", 4*time.Minute, "lab"), page("b", 4*time.Minute, "lab")}
	if as := Assign(pages, []store.LabWorker{seen("lab", time.Hour), seen("lab2", 0)}, now); len(as) != 0 {
		t.Errorf("nothing should move within WorkerGone: %v", as)
	}

	// Gone for good: its pages go to the live worker, saying why.
	out := Assign(pages, []store.LabWorker{seen("lab", 3*time.Hour), seen("lab2", 0)}, now)
	if len(out) != 2 || out[0].Worker != "lab2" || out[0].Reason != "lab gone, least loaded" {
		t.Errorf("reassignment = %+v", out)
	}

	// A new page goes where it was measured before (its reference is there), not to the least loaded.
	p := page("e", time.Minute, "")
	p.LastBy = map[string]time.Time{"lab": now.Add(-time.Hour)}
	busy := []LabPage{p, page("x", 20*time.Minute, "lab")}
	if as := got(Assign(busy, []store.LabWorker{seen("lab", 0), seen("lab2", 0)}, now)); as["e"] != "lab" {
		t.Errorf("history should win: %v", as)
	}

	// No live worker: nothing moves.
	if as := Assign([]LabPage{page("a", 0, "")}, []store.LabWorker{seen("lab", 20*time.Minute)}, now); len(as) != 0 {
		t.Errorf("no live worker, yet %v", as)
	}
}

func TestPageCostAndGap(t *testing.T) {
	t0 := time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
	runs := []store.VitalsRun{
		{Site: "lab", At: t0, Took: 3 * time.Minute},
		{Site: "lab", At: t0.Add(70 * time.Minute), Took: 4 * time.Minute},
		{Site: "old", At: t0.Add(80 * time.Minute)},
		{Site: "lab", At: t0.Add(140 * time.Minute)},
	}
	if c := MeanCost(runs, "lab"); c != 210*time.Second {
		t.Errorf("cost = %s", c)
	}
	if g := TypicalGap(runs, "lab"); g != 70*time.Minute {
		t.Errorf("gap = %s", g)
	}
	if l := (LabPage{Every: time.Hour, Cost: 6 * time.Minute}).Load(); l != 0.1 {
		t.Errorf("load = %v", l)
	}
}

// A worker running late (one run every 100 min for an hourly page) still gets
// its pages judged: the last three runs, however long they took — the former
// 3-hour window held two, and the warnings stopped without a word.
func TestVitalsJudgedOnTheLastRunsWhenLate(t *testing.T) {
	p := Defaults()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	var rows []store.VitalsRow
	for i := 4; i >= 0; i-- {
		rows = append(rows, run(now.Add(-time.Duration(i)*100*time.Minute), 6000, 0.02, 1500, 0))
	}
	inOldWindow := 0
	for _, r := range rows {
		if now.Sub(r.Time) <= 3*time.Hour {
			inOldWindow++
		}
	}
	if inOldWindow != 2 {
		t.Fatalf("the scenario needs the old window to hold 2 runs, got %d", inOldWindow)
	}
	ref := store.VitalsState{LCP: 2000 * time.Millisecond, LCPNoise: 100 * time.Millisecond, CLS: 0.02, PageBytes: 1500 << 10}
	recent := RecentVitals(p, rows)
	if len(recent) != 3 || !recent[2].Time.Equal(now) {
		t.Fatalf("recent = %d runs", len(recent))
	}
	if v := AssessVitals(p, time.Hour, ref, recent, 20); !v.Judged || len(v.Open) == 0 || v.Open[0] != VitalsLCP {
		t.Errorf("a late worker's page should still be judged: %+v", v)
	}
	if lb := VitalsLookback(p, time.Hour); lb != 6*time.Hour {
		t.Errorf("lookback = %s", lb)
	}
}
