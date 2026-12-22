package perf

import (
	"strings"
	"testing"
	"time"

	"eyoradar/internal/store"
)

func sample(at time.Time, server time.Duration, cache string) store.TimingRow {
	return store.TimingRow{Time: at, Status: 200, Server: server, Connect: 2 * time.Millisecond,
		Total: server + 10*time.Millisecond, Cache: cache}
}

func TestCacheClassDropsAge(t *testing.T) {
	for in, want := range map[string]string{
		"X-Drupal-Cache: MISS; X-Varnish-Cache: HIT; Age: 443": "X-Drupal-Cache: MISS; X-Varnish-Cache: HIT",
		"Age: 0; X-Cache: MISS":                                "X-Cache: MISS",
		"X-Drupal-Cache: HIT; X-Drupal-Dynamic-Cache: MISS":    "X-Drupal-Cache: HIT; X-Drupal-Dynamic-Cache: MISS",
		"": "",
	} {
		if got := CacheClass(in); got != want {
			t.Errorf("CacheClass(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLearnUsesTheDominantCacheClass(t *testing.T) {
	p := Defaults()
	now := time.Now()
	var rows []store.TimingRow
	for i := 0; i < 30; i++ { // the usual MISS around 300ms
		rows = append(rows, sample(now.Add(time.Duration(i)*time.Minute), time.Duration(290+i%5*5)*time.Millisecond, "X-Varnish-Cache: MISS; Age: 0"))
	}
	for i := 0; i < 10; i++ { // stray HITs, 3ms: must not drag the median
		rows = append(rows, sample(now, 3*time.Millisecond, "X-Varnish-Cache: HIT; Age: 12"))
	}
	rows = append(rows, store.TimingRow{Time: now, Status: 0, Error: "timeout"}) // failures never count
	b, ok := Learn(p, rows)
	if !ok {
		t.Fatal("30 comparable samples should be enough")
	}
	if b.CacheClass != "X-Varnish-Cache: MISS" || b.Samples != 30 {
		t.Errorf("class %q, samples %d", b.CacheClass, b.Samples)
	}
	if b.Server != 300*time.Millisecond || b.ServerNoise != 10*time.Millisecond {
		t.Errorf("server %v noise %v, want 300ms and 10ms", b.Server, b.ServerNoise)
	}
	if _, ok := Learn(p, rows[:15]); ok {
		t.Error("fewer than MinSamples comparable samples must keep observing")
	}
}

func TestAssess(t *testing.T) {
	p := Defaults()
	b := store.PerfBaseline{Server: 300 * time.Millisecond, ServerNoise: 10 * time.Millisecond, CacheClass: "c"}
	recent := func(ms ...int) []store.TimingRow {
		var out []store.TimingRow
		for _, v := range ms {
			out = append(out, sample(time.Now(), time.Duration(v)*time.Millisecond, "c"))
		}
		return out
	}
	// Trigger = max(20% of 300ms, 2 x 10ms, 10ms) = 60ms.
	if a, ok := Assess(p, b, recent(350, 355, 360), 20, false); !ok || a.Drifting || a.Trigger != 60*time.Millisecond {
		t.Errorf("+55ms is under the +60ms trigger: %+v", a)
	}
	a, _ := Assess(p, b, recent(380, 900, 370, 375, 372), 20, false)
	if !a.Drifting || a.Current != 375*time.Millisecond {
		t.Errorf("median +75ms (one slow page ignored) should drift: %+v", a)
	}
	if !strings.Contains(DriftMessage("[hub] www", b, a), "+25% vs baseline 300ms") {
		t.Errorf("message = %q", DriftMessage("[hub] www", b, a))
	}
	// Hysteresis: once drifting, it clears only under 80% of the trigger (48ms).
	if a, _ := Assess(p, b, recent(350, 352, 351), 20, true); !a.Drifting {
		t.Error("+51ms is above 80% of the trigger: still drifting")
	}
	if a, _ := Assess(p, b, recent(340, 345, 342), 20, true); a.Drifting {
		t.Error("+42ms is under 80% of the trigger: cleared")
	}
	// Too few recent samples: no verdict, the state stands.
	if a, ok := Assess(p, b, recent(900, 900), 20, true); ok || !a.Drifting {
		t.Error("2 samples cannot judge; the previous state must stand")
	}
	// The floor: on a 4ms cached page, +20% is noise.
	small := store.PerfBaseline{Server: 4 * time.Millisecond, ServerNoise: time.Millisecond, CacheClass: "c"}
	if a, _ := Assess(p, small, recent(9, 9, 9), 20, false); a.Drifting {
		t.Error("+5ms on a 4ms page is under the 10ms floor")
	}
}

func TestJudgeIsTheClosestLearnedNode(t *testing.T) {
	learned := func(site string, connect time.Duration) store.PerfBaseline {
		return store.PerfBaseline{Site: site, Connect: connect, ComputedAt: time.Now()}
	}
	all := []store.PerfBaseline{
		learned("edge2", 174*time.Millisecond), learned("ns", 51*time.Millisecond),
		{Site: "hub"}, // still observing: not eligible yet
	}
	if j, _ := Judge(all); j != "ns" {
		t.Errorf("judge = %q, want ns", j)
	}
	all = append(all, learned("hub", time.Millisecond))
	if j, _ := Judge(all); j != "hub" {
		t.Errorf("judge = %q, want hub", j)
	}
}

func TestParams(t *testing.T) {
	if err := Defaults().Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
	got := Params{MinFloor: -1, DefaultDrift: 35}.WithDefaults()
	if got.DefaultDrift != 35 || got.Observation != 24*time.Hour || got.MinFloor != 10*time.Millisecond {
		t.Errorf("WithDefaults = %+v", got)
	}
	if (Params{MinFloor: 0}).WithDefaults().MinFloor != 0 {
		t.Error("a 0 floor is a choice, not unset")
	}
	bad := Defaults()
	bad.Observation = 10 * time.Minute
	if err := bad.Validate(); err == nil {
		t.Error("a 10m observation must be refused")
	}
}
