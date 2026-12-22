package alert

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"eyoradar/internal/check"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type fakeNotifier struct {
	mu    sync.Mutex
	sent  []string
	waitc chan struct{}
}

func newFakeNotifier() *fakeNotifier {
	return &fakeNotifier{waitc: make(chan struct{}, 16)}
}

func (f *fakeNotifier) Send(ctx context.Context, title, message string) error {
	f.mu.Lock()
	f.sent = append(f.sent, title+" | "+message)
	f.mu.Unlock()
	f.waitc <- struct{}{}
	return nil
}

// waitSent waits for n total sends (they happen on goroutines).
func (f *fakeNotifier) waitSent(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		f.mu.Lock()
		got := len(f.sent)
		f.mu.Unlock()
		if got >= n {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]string(nil), f.sent...)
		}
		select {
		case <-f.waitc:
		case <-deadline:
			t.Fatalf("timed out waiting for %d sends, got %d", n, got)
		}
	}
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func testSetup(t *testing.T) (*store.Store, *config.Config, *fakeNotifier) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{
		Site: "local",
		Monitors: []config.Monitor{
			{Name: "web", Type: "ping", Host: "h", FailureThreshold: 3, Alerts: []string{"fake"}},
		},
	}
	return st, cfg, newFakeNotifier()
}

func result(ok bool, msg string) check.Result {
	return check.Result{Site: "local", Monitor: "web", Time: time.Now(), OK: ok, Message: msg}
}

func TestThresholdAndRecovery(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}

	// Two failures: below threshold, no alert, no incident.
	e.Process(result(false, "boom"))
	e.Process(result(false, "boom"))
	if fake.count() != 0 {
		t.Fatalf("premature alert: %v", fake.sent)
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("premature incident")
	}

	// Third failure crosses the threshold.
	e.Process(result(false, "boom"))
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "DOWN: [local] web") || !strings.Contains(sent[0], "boom") {
		t.Errorf("down alert = %q", sent[0])
	}
	if open, _ := st.HasOpenIncident("local", "web"); !open {
		t.Fatal("expected incident")
	}

	// Still failing: no repeat alert.
	e.Process(result(false, "boom"))
	if fake.count() != 1 {
		t.Fatalf("repeat alert: %v", fake.sent)
	}

	// Recovery.
	e.Process(result(true, ""))
	sent = fake.waitSent(t, 2)
	if !strings.Contains(sent[1], "UP: [local] web") || !strings.Contains(sent[1], "recovered") {
		t.Errorf("up alert = %q", sent[1])
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("incident should be resolved")
	}
}

func warnResult(msg string) check.Result {
	return check.Result{Site: "local", Monitor: "web", Time: time.Now(), OK: true, Warning: true, Message: msg}
}

// TestWarningThresholdAndClear (semantics aligned with upstream
// Gjallar 0.11): WARNING is notified once after threshold consecutive warning
// results, never re-alerted, and WARNING CLEARED once on the first clean pass.
// No incident at any point — the service is up.
func TestWarningThresholdAndClear(t *testing.T) {
	st, cfg, fake := testSetup(t) // threshold 3
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	cert := "TLS certificate expires in 13d (2026-09-22)"
	e.Process(warnResult(cert))
	e.Process(warnResult(cert))
	if fake.count() != 0 {
		t.Fatalf("below threshold must stay silent: %v", fake.sent)
	}
	e.Process(warnResult(cert))
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "WARNING: [local] web") || !strings.Contains(sent[0], cert) {
		t.Errorf("warning notification = %q", sent[0])
	}
	e.Process(warnResult(cert))
	e.Process(warnResult(cert))
	if fake.count() != 1 {
		t.Fatalf("a warning is never re-alerted: %v", fake.sent)
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("a warning must never open an incident")
	}
	e.Process(result(true, ""))
	sent = fake.waitSent(t, 2)
	if !strings.Contains(sent[1], "WARNING CLEARED: [local] web") {
		t.Errorf("clear notification = %q", sent[1])
	}
}

// TestWarningBelowThreshold: a flapping condition (one lossy ping sample)
// that clears before the threshold produces no notification at all.
func TestWarningBelowThreshold(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	e.Process(warnResult("33% loss, avg 12ms"))
	e.Process(warnResult("33% loss, avg 12ms"))
	e.Process(result(true, ""))
	e.Process(warnResult("33% loss, avg 12ms"))
	if fake.count() != 0 {
		t.Fatalf("flapping below threshold must be silent: %v", fake.sent)
	}
}

// TestWarningThenDown: a real failure supersedes the warning — DOWN/UP work as
// usual and the warning is not re-notified on the way down.
func TestWarningThenDown(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	for i := 0; i < 3; i++ {
		e.Process(warnResult("TLS certificate expires in 13d"))
	}
	fake.waitSent(t, 1) // WARNING
	for i := 0; i < 3; i++ {
		e.Process(result(false, "boom"))
	}
	sent := fake.waitSent(t, 2)
	if !strings.Contains(sent[1], "DOWN: [local] web") {
		t.Errorf("expected DOWN after the warning, got %q", sent[1])
	}
	if fake.count() != 2 {
		t.Fatalf("no extra warning traffic while going down: %v", fake.sent)
	}
}

// TestRecoveryWithWarningIsOneMessage: a service coming back already in a
// warning state sends ONE message — UP carrying the condition — not UP then
// WARNING.
func TestRecoveryWithWarningIsOneMessage(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	for i := 0; i < 3; i++ {
		e.Process(result(false, "boom"))
	}
	fake.waitSent(t, 1) // DOWN
	cert := "TLS certificate expires in 13d (2026-09-22)"
	e.Process(warnResult(cert))
	sent := fake.waitSent(t, 2)
	if !strings.Contains(sent[1], "UP: [local] web") || !strings.Contains(sent[1], cert) {
		t.Errorf("UP should carry the warning condition: %q", sent[1])
	}
	// Still warning afterwards: adopted silently, no WARNING notification.
	for i := 0; i < 4; i++ {
		e.Process(warnResult(cert))
	}
	if fake.count() != 2 {
		t.Fatalf("the adopted warning must not be re-notified: %v", fake.sent)
	}
	// It clears like any warning.
	e.Process(result(true, ""))
	sent = fake.waitSent(t, 3)
	if !strings.Contains(sent[2], "WARNING CLEARED") {
		t.Errorf("clear after adopted warning = %q", sent[2])
	}
}

// TestWarningSeededFromStore: the last stored result seeds the state, so a
// restart or SIGHUP reload during a long-lived warning does not re-notify it
// — while a warning that began during the downtime is still notified.
func TestWarningSeededFromStore(t *testing.T) {
	st, cfg, fake := testSetup(t)
	cert := "TLS certificate expires in 13d (2026-09-22)"
	// The previous process already stored (and notified) the warning.
	st.InsertResultFull("local", "web", time.Now(), true, true, time.Millisecond, cert)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	for i := 0; i < 5; i++ {
		e.Process(warnResult(cert))
	}
	if fake.count() != 0 {
		t.Fatalf("a warning already notified before the restart must not re-fire: %v", fake.sent)
	}
	e.Process(result(true, ""))
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "WARNING CLEARED") {
		t.Errorf("seeded warning should still clear: %q", sent[0])
	}

	// Fresh database: a warning is new, and notifies after the threshold.
	st2, cfg2, fake2 := testSetup(t)
	e2, _ := NewEngine(cfg2, st2, map[string]Notifier{"fake": fake2})
	for i := 0; i < 3; i++ {
		e2.Process(warnResult(cert))
	}
	if got := fake2.waitSent(t, 1); !strings.Contains(got[0], "WARNING:") {
		t.Errorf("new warning should notify: %q", got[0])
	}
}

func TestNodeLinkInMessage(t *testing.T) {
	st, cfg, fake := testSetup(t)
	cfg.PublicURL = "https://eyoradar.example.com"
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	e.Process(result(false, "boom"))
	e.Process(result(false, "boom"))
	e.Process(result(false, "boom")) // crosses threshold
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "https://eyoradar.example.com") {
		t.Errorf("alert should link back to the emitting node: %q", sent[0])
	}
}

func TestRealert(t *testing.T) {
	st, cfg, fake := testSetup(t)
	cfg.Monitors[0].Realert = config.Duration(time.Hour)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})

	at := func(offset time.Duration, ok bool) check.Result {
		return check.Result{Monitor: "web", Time: time.Unix(1000, 0).Add(offset), OK: ok, Message: "boom"}
	}

	// Cross the threshold: one DOWN alert.
	e.Process(at(0, false))
	e.Process(at(time.Minute, false))
	e.Process(at(2*time.Minute, false))
	fake.waitSent(t, 1)

	// Still failing within the realert window: silent.
	e.Process(at(30*time.Minute, false))
	if fake.count() != 1 {
		t.Fatalf("premature realert: %v", fake.sent)
	}

	// Past the window: STILL DOWN reminder.
	e.Process(at(62*time.Minute+2*time.Minute, false))
	sent := fake.waitSent(t, 2)
	if !strings.Contains(sent[1], "STILL DOWN: [local] web") || !strings.Contains(sent[1], "still down after") {
		t.Errorf("realert = %q", sent[1])
	}

	// The reminder resets the window.
	e.Process(at(90*time.Minute, false))
	if fake.count() != 2 {
		t.Fatalf("window not reset: %v", fake.sent)
	}

	// And recovery still fires normally.
	e.Process(at(3*time.Hour, true))
	sent = fake.waitSent(t, 3)
	if !strings.Contains(sent[2], "UP: [local] web") {
		t.Errorf("recovery = %q", sent[2])
	}
}

func TestNoRealertWhenDisabled(t *testing.T) {
	st, cfg, fake := testSetup(t) // Realert unset = 0 = disabled
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	base := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		e.Process(check.Result{Monitor: "web", Time: base, OK: false, Message: "boom"})
	}
	fake.waitSent(t, 1)
	e.Process(check.Result{Monitor: "web", Time: base.Add(100 * time.Hour), OK: false, Message: "boom"})
	if fake.count() != 1 {
		t.Fatalf("unexpected realert: %v", fake.sent)
	}
}

func TestFlappingBelowThreshold(t *testing.T) {
	st, cfg, fake := testSetup(t)
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	for i := 0; i < 5; i++ {
		e.Process(result(false, "blip"))
		e.Process(result(false, "blip"))
		e.Process(result(true, "")) // recovers before the 3rd failure
	}
	if fake.count() != 0 {
		t.Errorf("flapping below threshold alerted: %v", fake.sent)
	}
}

func TestRestartWithOpenIncident(t *testing.T) {
	st, cfg, fake := testSetup(t)
	if err := st.OpenIncident("local", "web", "pre-restart", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	// Still failing after restart: no duplicate DOWN alert.
	e.Process(result(false, "still down"))
	if fake.count() != 0 {
		t.Fatalf("duplicate DOWN after restart: %v", fake.sent)
	}
	// Recovery after restart fires UP and resolves the pre-restart incident.
	e.Process(result(true, ""))
	sent := fake.waitSent(t, 1)
	if !strings.Contains(sent[0], "UP: [local] web") {
		t.Errorf("alert = %q", sent[0])
	}
	if open, _ := st.HasOpenIncident("local", "web"); open {
		t.Fatal("incident should be resolved")
	}
}

// TestConsolidation groups an internal and an external probe into a service and
// checks the per-member prefixing and the service divergence / recovery alerts.
func TestConsolidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{
		Site: "hub", Consolidation: "all-up",
		Defaults: config.Defaults{Alerts: []string{"fake"}},
		Monitors: []config.Monitor{
			{Name: "web", Type: "ping", Host: "h", FailureThreshold: 1, Alerts: []string{"fake"}},
		},
		Services: []config.Service{{Name: "web-svc", Members: []config.ServiceMember{
			{Site: "inside", Monitor: "web"}, {Site: "edge", Monitor: "web"},
		}}},
	}
	fake := newFakeNotifier()
	e, _ := NewEngine(cfg, st, map[string]Notifier{"fake": fake})

	res := func(site string, ok bool) check.Result {
		return check.Result{Site: site, Monitor: "web", Time: time.Now(), OK: ok, Message: "x"}
	}

	// Both members up: establishes the service baseline, no alert.
	e.Process(res("inside", true))
	e.Process(res("edge", true))
	if fake.count() != 0 {
		t.Fatalf("baseline should be silent: %v", fake.sent)
	}

	// edge goes down: a per-member DOWN and a DIVERGENCE (inside still up).
	e.Process(res("edge", false))
	sent := fake.waitSent(t, 2)
	joined := strings.Join(sent, "\n")
	if !strings.Contains(joined, "DOWN: [edge] web") {
		t.Errorf("missing per-member down alert: %v", sent)
	}
	if !strings.Contains(joined, "DIVERGENCE: web-svc") || !strings.Contains(joined, "inside/web UP") {
		t.Errorf("missing divergence alert: %v", sent)
	}

	// inside also down: per-member DOWN only (service already down).
	e.Process(res("inside", false))
	sent = fake.waitSent(t, 3)
	if !strings.Contains(strings.Join(sent, "\n"), "DOWN: [inside] web") {
		t.Errorf("missing inside down: %v", sent)
	}

	// Both recover: inside up (still 1/2, no flip), then edge up flips to UP.
	e.Process(res("inside", true))
	e.Process(res("edge", true))
	sent = fake.waitSent(t, 6)
	joined = strings.Join(sent, "\n")
	if !strings.Contains(joined, "CONSOLIDATED UP: web-svc") {
		t.Errorf("missing consolidated recovery: %v", sent)
	}
}

func TestFreeMobile(t *testing.T) {
	var gotQuery url.Values
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.WriteHeader(status)
	}))
	defer srv.Close()

	fm := NewFreeMobile("123", "key")
	fm.BaseURL = srv.URL

	if err := fm.Send(context.Background(), "[eyoRadar] DOWN: web", "web — boom"); err != nil {
		t.Fatal(err)
	}
	if gotQuery.Get("user") != "123" || gotQuery.Get("pass") != "key" {
		t.Errorf("credentials = %v", gotQuery)
	}
	if msg := gotQuery.Get("msg"); !strings.Contains(msg, "DOWN: web") || !strings.Contains(msg, "boom") {
		t.Errorf("msg = %q", msg)
	}

	for code, want := range map[int]string{
		http.StatusPaymentRequired:     "quota",
		http.StatusForbidden:           "credentials",
		http.StatusInternalServerError: "server error",
	} {
		status = code
		err := fm.Send(context.Background(), "t", "m")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d: err = %v, want %q", code, err, want)
		}
	}
}

func TestBuildNotifiers(t *testing.T) {
	ns, err := BuildNotifiers(map[string]config.Alert{
		"sms": {Type: "freemobile", User: "u", Pass: "p"},
	})
	if err != nil || ns["sms"] == nil {
		t.Fatalf("BuildNotifiers: %v", err)
	}
	if _, err := BuildNotifiers(map[string]config.Alert{
		"bad": {URL: "not-a-shoutrrr-url"},
	}); err == nil {
		t.Fatal("expected error for invalid shoutrrr URL")
	}
}

// TestHotReloadThresholdAndRouting proves that changing a monitor's failure
// threshold and alert routing takes effect immediately — not frozen at the
// monitor's first observation (the reviewer's finding #1).
func TestHotReloadThresholdAndRouting(t *testing.T) {
	st, cfg, fake := testSetup(t) // monitor "web": threshold 3, alerts ["fake"]
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	// Baseline: 3 failures before DOWN, routed to "fake".
	e.Process(result(false, "boom"))
	e.Process(result(false, "boom"))
	if fake.count() != 0 {
		t.Fatal("premature alert at threshold 3")
	}
	e.Process(result(false, "boom"))
	fake.waitSent(t, 1)
	e.Process(result(true, "")) // recover
	fake.waitSent(t, 2)

	// Admin lowers the threshold to 2 and reroutes to a new channel.
	fake2 := newFakeNotifier()
	cfg.Monitors[0].FailureThreshold = 2
	cfg.Monitors[0].Alerts = []string{"fake2"}
	e.SetConfig(cfg)
	e.SetNotifiers(map[string]Notifier{"fake": fake, "fake2": fake2})

	e.Process(result(false, "boom")) // 1st
	if fake2.count() != 0 {
		t.Fatal("premature alert at new threshold 2")
	}
	e.Process(result(false, "boom")) // 2nd → DOWN, via the NEW channel
	got := fake2.waitSent(t, 1)
	if !strings.Contains(got[0], "DOWN") {
		t.Errorf("expected DOWN via new channel, got %q", got[0])
	}
	if fake.count() != 2 {
		t.Errorf("old channel received a stale alert after rerouting: %d sends", fake.count())
	}
}

// TestRestoreIncidentStart proves the outage duration is measured from the
// incident's real start after a restart, not from the restart time (finding #2).
func TestRestoreIncidentStart(t *testing.T) {
	st, cfg, fake := testSetup(t)
	// A pre-existing open incident that started 2h ago (i.e. before this restart).
	st.OpenIncident("local", "web", "boom", time.Now().Add(-2*time.Hour))

	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake})
	if err != nil {
		t.Fatal(err)
	}
	e.Process(result(true, "")) // recovery now
	got := fake.waitSent(t, 1)
	if !strings.Contains(got[0], "UP") || !strings.Contains(got[0], "recovered after") {
		t.Fatalf("expected a recovery alert, got %q", got[0])
	}
	// ~2h, so the duration string contains "h"; the bug (downSince=now) would
	// have produced "recovered after 0s".
	if !strings.Contains(got[0], "h") {
		t.Errorf("duration should reflect the real 2h outage, got %q", got[0])
	}
}

// TestConsolidationFollowsMemberChannels: a service's consolidated alerts go to
// its members' channels (a client's service reaches the client's channel), not
// to the default channels the members do not use.
func TestConsolidationFollowsMemberChannels(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{
		Site: "hub", Consolidation: "all-up",
		Defaults: config.Defaults{Alerts: []string{"ops"}},
		Monitors: []config.Monitor{
			{Name: "web", Type: "ping", Host: "h", FailureThreshold: 1, Alerts: []string{"client"}},
		},
		Services: []config.Service{{Name: "web-svc", Members: []config.ServiceMember{
			{Site: "a", Monitor: "web"}, {Site: "b", Monitor: "web"},
		}}},
	}
	ops, client := newFakeNotifier(), newFakeNotifier()
	e, _ := NewEngine(cfg, st, map[string]Notifier{"ops": ops, "client": client})
	res := func(site string, ok bool) check.Result {
		return check.Result{Site: site, Monitor: "web", Time: time.Now(), OK: ok, Message: "x"}
	}
	e.Process(res("a", true))
	e.Process(res("b", true))
	e.Process(res("b", false)) // per-member DOWN + DIVERGENCE
	sent := client.waitSent(t, 2)
	if !strings.Contains(strings.Join(sent, "\n"), "DIVERGENCE: web-svc") {
		t.Errorf("the client channel should get the divergence: %v", sent)
	}
	time.Sleep(50 * time.Millisecond) // sends are asynchronous
	if n := ops.count(); n != 0 {
		t.Errorf("the default channel, unused by the members, got %d alerts", n)
	}
}

// richNotifier lays alerts out itself, like Slack.
type richNotifier struct {
	*fakeNotifier
	alerts []Alert
}

func (r *richNotifier) SendAlert(ctx context.Context, a Alert) error {
	r.mu.Lock()
	r.alerts = append(r.alerts, a)
	r.mu.Unlock()
	return r.Send(ctx, a.Title, a.Text())
}

// A channel that lays alerts out gets the probe, what it checks and the
// root cause as facts; a text channel gets the same text as before.
func TestAlertFacts(t *testing.T) {
	st, cfg, fake := testSetup(t)
	cfg.PublicURL = "https://radar.example"
	cfg.Monitors = []config.Monitor{{Name: "web", Type: "http", URL: "https://www.example.org/", FailureThreshold: 1, Alerts: []string{"fake", "rich"}}}
	rich := &richNotifier{fakeNotifier: newFakeNotifier()}
	e, err := NewEngine(cfg, st, map[string]Notifier{"fake": fake, "rich": rich})
	if err != nil {
		t.Fatal(err)
	}
	e.Process(result(false, "HTTP 503"))
	e.Process(result(true, ""))
	text := fake.waitSent(t, 2)
	rich.waitSent(t, 2)
	if text[0] != "[eyoRadar] DOWN: [local] web | [local] web — HTTP 503 (1 consecutive failures)\nhttps://radar.example" {
		t.Errorf("text alert = %q", text[0])
	}
	rich.mu.Lock()
	defer rich.mu.Unlock()
	down, up := rich.alerts[0], rich.alerts[1]
	if !strings.Contains(down.Title, "DOWN") {
		down, up = up, down // sent from goroutines: either order
	}
	facts := map[string]Fact{}
	for _, f := range down.Facts {
		facts[f.Label] = f
	}
	if down.Monitor != "web" || down.PageURL() != "https://radar.example/monitor/web" ||
		facts["Checked URL"].Value != "https://www.example.org/" || facts["Root cause"].Value != "HTTP 503" ||
		facts["Started at"].At.IsZero() {
		t.Errorf("down alert = %+v", down)
	}
	if len(up.Facts) != 2 || up.Facts[1].Label != "Duration" {
		t.Errorf("up facts = %+v", up.Facts)
	}
}
