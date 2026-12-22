package perf

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type sent struct{ monitor, title, message string }

type fakeNotifier struct{ got []sent }

func (f *fakeNotifier) NotifyPerf(monitor, title, message string) {
	f.got = append(f.got, sent{monitor, title, message})
}

// trackerFixture: a tracker on a real store with a controlled clock, and a
// helper that stores a timing then observes it, as the hub's consumer does.
func trackerFixture(t *testing.T) (*Tracker, *store.Store, *fakeNotifier, *time.Time, func(site string, m config.Monitor, server time.Duration)) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fn := &fakeNotifier{}
	tr := NewTracker(st, fn)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	tr.now = func() time.Time { return now }
	feed := func(site string, m config.Monitor, server time.Duration) {
		t.Helper()
		connect := time.Millisecond
		if site != "hub" {
			connect = 80 * time.Millisecond
		}
		if err := st.InsertTiming(site, m.Name, store.TimingRow{Time: now, Status: 200, Server: server,
			Connect: connect, Total: server + connect, Cache: "X-Varnish-Cache: MISS"}); err != nil {
			t.Fatal(err)
		}
		if err := tr.Observe(site, m); err != nil {
			t.Fatal(err)
		}
	}
	return tr, st, fn, &now, feed
}

func TestTrackerLifecycle(t *testing.T) {
	tr, st, fn, now, feed := trackerFixture(t)
	m := config.Monitor{Name: "www", URL: "https://example.org/", Category: "Clients", Group: "Globex", Timings: config.Duration(15 * time.Minute), CacheBust: true}

	// 24h of observation at 15 minutes, from two nodes: no verdict meanwhile.
	for i := 0; i <= 96; i++ {
		feed("hub", m, 300*time.Millisecond+time.Duration(i%3)*time.Millisecond)
		feed("ns", m, 380*time.Millisecond)
		*now = now.Add(15 * time.Minute)
	}
	hub, _, _ := st.GetBaseline("hub", "www")
	if hub.Observing() || hub.Server != 301*time.Millisecond {
		t.Fatalf("after 24h the hub's reference should be learned at ~301ms: %+v", hub)
	}
	if len(fn.got) != 0 {
		t.Fatalf("no alert during the observation: %v", fn.got)
	}

	// The group tunes its drift to 30%: +80ms (+27%) no longer alerts...
	st.SetPerfDrift(store.PerfDrift{Scope: "group", Key: "clients/globex", Pct: 30, UpdatedBy: "client"})
	for i := 0; i < 8; i++ {
		feed("hub", m, 381*time.Millisecond)
		*now = now.Add(15 * time.Minute)
	}
	if len(fn.got) != 0 {
		t.Fatalf("+27%% is under the group's +30%%: %v", fn.got)
	}
	// ... +150ms (+50%) does, once, from the judged node only.
	for i := 0; i < 8; i++ {
		feed("hub", m, 450*time.Millisecond)
		feed("ns", m, 900*time.Millisecond) // far node: never judged
		*now = now.Add(15 * time.Minute)
	}
	if len(fn.got) != 1 || !strings.Contains(fn.got[0].title, "PERF DRIFT: [hub] www") ||
		!strings.Contains(fn.got[0].message, "+50% vs baseline 301ms (alerts above +30%") {
		t.Fatalf("want one drift warning from hub: %v", fn.got)
	}
	// Recovery clears it, once.
	for i := 0; i < 8; i++ {
		feed("hub", m, 300*time.Millisecond)
		*now = now.Add(15 * time.Minute)
	}
	if len(fn.got) != 2 || !strings.Contains(fn.got[1].title, "PERF DRIFT CLEARED: [hub] www") {
		t.Fatalf("want the clearing: %v", fn.got)
	}

	// Drift again, then a reset by the client: cleared with who reset it, and
	// the observation starts over.
	for i := 0; i < 8; i++ {
		feed("hub", m, 600*time.Millisecond)
		*now = now.Add(15 * time.Minute)
	}
	if err := tr.Reset("www", "client"); err != nil {
		t.Fatal(err)
	}
	last := fn.got[len(fn.got)-1]
	if len(fn.got) != 4 || !strings.Contains(last.message, "reference reset by client") {
		t.Fatalf("a reset must clear the open warning: %v", fn.got)
	}
	if b, _, _ := st.GetBaseline("hub", "www"); !b.Observing() || b.ResetBy != "client" || b.Drifting {
		t.Errorf("reset should restart the observation: %+v", b)
	}

	// Another URL is another page: the reference is learned again.
	feed("hub", m, 300*time.Millisecond)
	m.URL = "https://example.org/fr"
	feed("hub", m, 300*time.Millisecond)
	if b, _, _ := st.GetBaseline("hub", "www"); b.Signature != Signature("https://example.org/fr", true) || !b.Observing() {
		t.Errorf("a changed URL must restart the observation: %+v", b)
	}
}

func TestThresholdPrecedence(t *testing.T) {
	_, st, _, _, _ := trackerFixture(t)
	p := Defaults()
	m := config.Monitor{Name: "www", Category: "Clients", Group: "Globex"}
	if th, _ := ThresholdFor(st, p, m); th.Pct != 20 || th.Scope != "" {
		t.Errorf("default = %+v", th)
	}
	st.SetPerfDrift(store.PerfDrift{Scope: "group", Key: "clients/globex", Pct: 30})
	if th, _ := ThresholdFor(st, p, m); th.Pct != 30 || th.Scope != "group" {
		t.Errorf("group = %+v", th)
	}
	st.SetPerfDrift(store.PerfDrift{Scope: "probe", Key: "www", Pct: 50})
	if th, _ := ThresholdFor(st, p, m); th.Pct != 50 || th.Scope != "probe" {
		t.Errorf("probe = %+v", th)
	}
	st.SetPerfDrift(store.PerfDrift{Scope: "probe", Key: "www"}) // 0 removes it
	if th, _ := ThresholdFor(st, p, m); th.Pct != 30 {
		t.Errorf("after removal = %+v", th)
	}
}
