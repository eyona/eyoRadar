package perf

import (
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

func run(at time.Time, lcpMS int, cls float64, kb int64, noDims int) store.VitalsRow {
	r := store.VitalsRow{Site: "lab", Monitor: "www", Profile: "mobile", Time: at, Runs: 3,
		LCP: time.Duration(lcpMS) * time.Millisecond, CLS: cls, PageBytes: kb << 10, NoDims: noDims}
	if noDims > 0 {
		r.NoDimsList = []string{"https://example.org/hero.jpg"}
		r.LargestImage, r.LargestBytes = "https://example.org/hero.jpg", 4<<20
	}
	return r
}

func TestAssessVitals(t *testing.T) {
	p := Defaults()
	every := time.Hour
	ref := store.VitalsState{LCP: 2000 * time.Millisecond, LCPNoise: 100 * time.Millisecond, CLS: 0.02, PageBytes: 1500 << 10}
	now := time.Now()
	runs := func(lcp int, cls float64, kb int64, nd int) []store.VitalsRow {
		return []store.VitalsRow{run(now.Add(-2*time.Hour), lcp, cls, kb, nd), run(now.Add(-time.Hour), lcp, cls, kb, nd), run(now, lcp, cls, kb, nd)}
	}
	if v := AssessVitals(p, every, ref, runs(2100, 0.03, 1600, 0), 20); len(v.Open) != 0 || !v.Judged {
		t.Errorf("steady page should raise nothing: %+v", v.Open)
	}
	// The release of a 4 MB hero image without dimensions: weight, LCP and the
	// missing size all fire; CLS leaves the good band.
	v := AssessVitals(p, every, ref, runs(3100, 0.18, 5800, 1), 20)
	if strings.Join(v.Open, ",") != "cls,lcp,nodims,weight" {
		t.Errorf("open = %v", v.Open)
	}
	if _, msg := vitalsMessage(VitalsWeight, "[lab] www", ref, v); !strings.Contains(msg, "heaviest image https://example.org/hero.jpg (4.0 MB)") {
		t.Errorf("weight message = %q", msg)
	}
	// Images without dimensions alert from the very next run, before any median.
	one := []store.VitalsRow{run(now, 2000, 0.02, 1500, 2)}
	if v := AssessVitals(p, every, ref, one, 20); strings.Join(v.Open, ",") != "nodims" || v.Judged {
		t.Errorf("one run with 2 unsized images: %+v", v)
	}
	// Hysteresis: LCP open, now +450ms (trigger 400ms; clears under 320ms) stays open.
	ref.Alerts = []string{VitalsLCP}
	if v := AssessVitals(p, every, ref, runs(2350, 0.02, 1500, 0), 20); strings.Join(v.Open, ",") != "lcp" {
		t.Errorf("+350ms is above 80%% of the trigger: still open, got %v", v.Open)
	}
	if v := AssessVitals(p, every, ref, runs(2250, 0.02, 1500, 0), 20); len(v.Open) != 0 {
		t.Errorf("+250ms clears, got %v", v.Open)
	}
	// Small drifts under the floors never alert: +200ms LCP on a fast page, +100 KB.
	fast := store.VitalsState{LCP: 800 * time.Millisecond, PageBytes: 300 << 10}
	if v := AssessVitals(p, every, fast, runs(1000, 0, 400, 0), 20); len(v.Open) != 0 {
		t.Errorf("drifts under the floors alerted: %v", v.Open)
	}
}

func TestLearnVitalsAdaptsToTheCadence(t *testing.T) {
	p := Defaults()
	var rows []store.VitalsRow
	for i := 0; i < 18; i++ { // 24h at 1h, a few runs lost
		rows = append(rows, run(time.Now(), 2000+i*10, 0.02, 1500, 0))
	}
	ref, ok := LearnVitals(p, time.Hour, rows)
	if !ok || ref.LCP != 2090*time.Millisecond || ref.Samples != 18 {
		t.Errorf("18 hourly runs should make a reference: %+v %v", ref, ok)
	}
	if _, ok := LearnVitals(p, time.Hour, rows[:10]); ok {
		t.Error("10 runs out of 24 are not enough")
	}
}

func TestObserveVitalsLifecycle(t *testing.T) {
	tr, st, fn, now, _ := trackerFixture(t)
	m := config.Monitor{Name: "www", URL: "https://example.org/", Vitals: config.Duration(time.Hour)}
	feed := func(lcp int, cls float64, kb int64, nd int) {
		t.Helper()
		if err := st.InsertVitals(run(*now, lcp, cls, kb, nd)); err != nil {
			t.Fatal(err)
		}
		if err := tr.ObserveVitals("lab", "mobile", m); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Hour)
	}
	*now = time.Date(2026, 10, 7, 2, 0, 0, 0, time.Local) // learned at 2 a.m., as in production
	for i := 0; i <= 24; i++ {
		feed(2000, 0.02, 1500, 0)
	}
	if s, _, _ := st.GetVitalsState("lab", "www", "mobile"); s.Observing() || s.LCP != 2000*time.Millisecond {
		t.Fatalf("reference should be learned after 24h: %+v", s)
	}
	// The night goes by in silence; the baseline is announced once, at 8.
	for now.Hour() != 8 {
		feed(2000, 0.02, 1500, 0)
	}
	if len(fn.got) != 0 {
		t.Fatalf("nothing should be sent at night: %v", fn.got)
	}
	feed(2000, 0.02, 1500, 0)
	if len(fn.got) != 1 || fn.got[0].title != "[eyoRadar] VITALS BASELINE: [lab] www" ||
		!strings.Contains(fn.got[0].message, "LCP 2.00s, good") {
		t.Fatalf("want the baseline at 8: %v", fn.got)
	}
	feed(2000, 0.02, 1500, 1) // the release: one image without dimensions
	if len(fn.got) != 2 || !strings.Contains(fn.got[1].title, "IMAGES WITHOUT DIMENSIONS: [lab] www") {
		t.Fatalf("want the no-dims warning at once, and the baseline only once: %v", fn.got)
	}
	feed(2000, 0.02, 1500, 0) // fixed
	if len(fn.got) != 3 || !strings.Contains(fn.got[2].title, "IMAGES WITHOUT DIMENSIONS CLEARED") {
		t.Fatalf("want the clearing: %v", fn.got)
	}
	// A reset by the client restarts the vitals reference too.
	tr.Reset("www", "client")
	if s, _, _ := st.GetVitalsState("lab", "www", "mobile"); !s.Observing() || s.ResetBy != "client" {
		t.Errorf("reset should restart the vitals observation: %+v", s)
	}
}

// A page already slow when learned never drifts: the baseline is where it is said.
func TestVitalsBaselineRatesThePage(t *testing.T) {
	ref := store.VitalsState{Samples: 18, LCP: 7100 * time.Millisecond, CLS: 0.004, PageBytes: 10 << 20, NoDims: 2}
	v := VitalsVerdict{NoDimsList: []string{"a.png", "b.png"}, LargestImage: "hero.jpg", LargestBytes: 2 << 20}
	title, msg := vitalsBaseline("[lab] cnl", ref, v, 20)
	for _, want := range []string{"LCP 7.10s, poor", "good under 2.50s, poor over 4.00s", "CLS 0.004, good",
		"page 10.0 MB", "2 image(s) without width/height · a.png, b.png", "heaviest image hero.jpg (2.0 MB)", "more than 20%", "CLS passes 0.10"} {
		if !strings.Contains(msg, want) {
			t.Errorf("baseline lacks %q: %s", want, msg)
		}
	}
	if title != "VITALS BASELINE" {
		t.Errorf("title = %q", title)
	}
	if got := Rating(3000, 2500, 4000); got != "needs improvement" {
		t.Errorf("Rating(3s) = %q", got)
	}
}
