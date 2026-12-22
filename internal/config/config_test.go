package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "eyoradar.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const validConfig = `
listen: ":9090"
alerts:
  tg:
    url: "telegram://token@telegram?chats=1"
  sms:
    type: freemobile
    user: "123"
    pass: "abc"
defaults:
  interval: 30s
  alerts: [tg]
monitors:
  - name: web
    type: http
    url: "https://example.com"
    expect_status: 200
    body_regex: 'ok'
  - name: db
    type: postgres
    dsn: "postgres://u:p@h/db"
    query: "SELECT 1"
    rule: "== 1"
    interval: 2m
    alerts: [sms]
  - name: gw
    type: ping
    host: "127.0.0.1"
  - name: prom
    type: prometheus
    url: "http://h:9100/metrics"
    metric: "up"
    rule: "> 0"
  - name: ora
    type: oracle
    dsn: "oracle://u:p@h:1521/svc"
    query: "SELECT status FROM v$instance"
    rule: "~ OPEN"
`

func TestLoadValid(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != ":9090" {
		t.Errorf("Listen = %q", cfg.Listen)
	}
	if cfg.Database != "eyoradar.db" {
		t.Errorf("Database default = %q", cfg.Database)
	}
	if cfg.Retention.D() != 365*24*time.Hour {
		t.Errorf("Retention default = %v, want 1 year", cfg.Retention.D())
	}
	web := cfg.Monitors[0]
	if web.Interval.D() != 30*time.Second {
		t.Errorf("web interval (from defaults) = %v", web.Interval.D())
	}
	if web.Timeout.D() != 10*time.Second {
		t.Errorf("web timeout (builtin default) = %v", web.Timeout.D())
	}
	if web.FailureThreshold != 3 {
		t.Errorf("web failure_threshold = %d", web.FailureThreshold)
	}
	if len(web.Alerts) != 1 || web.Alerts[0] != "tg" {
		t.Errorf("web alerts (from defaults) = %v", web.Alerts)
	}
	if web.Method != "GET" {
		t.Errorf("web method default = %q", web.Method)
	}
	db := cfg.Monitors[1]
	if db.Interval.D() != 2*time.Minute {
		t.Errorf("db interval = %v", db.Interval.D())
	}
	if len(db.Alerts) != 1 || db.Alerts[0] != "sms" {
		t.Errorf("db alerts = %v", db.Alerts)
	}
	if cfg.Monitors[2].Count != 3 {
		t.Errorf("ping count default = %d", cfg.Monitors[2].Count)
	}
}

func TestEnvExpansion(t *testing.T) {
	t.Setenv("EYORADAR_TEST_TOKEN", "s3cret")
	cfg, err := Load(writeConfig(t, `
alerts:
  tg:
    url: "telegram://${EYORADAR_TEST_TOKEN}@telegram?chats=1"
monitors:
  - name: ora
    type: oracle
    dsn: "oracle://u:${EYORADAR_TEST_TOKEN}@h:1521/svc"
    query: "SELECT status FROM v$instance"
    rule: "~ ^OPEN$"
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Alerts["tg"].URL != "telegram://s3cret@telegram?chats=1" {
		t.Errorf("alert url = %q", cfg.Alerts["tg"].URL)
	}
	if cfg.Monitors[0].DSN != "oracle://u:s3cret@h:1521/svc" {
		t.Errorf("dsn = %q", cfg.Monitors[0].DSN)
	}
	// Bare $ in regex rules must survive untouched.
	if cfg.Monitors[0].Rule != "~ ^OPEN$" {
		t.Errorf("rule mangled: %q", cfg.Monitors[0].Rule)
	}
}

func TestEnvExpansionUndefined(t *testing.T) {
	_, err := Load(writeConfig(t, `
monitors:
  - name: x
    type: ping
    host: "${EYORADAR_TEST_NO_SUCH_VAR}"
`))
	if err == nil || !strings.Contains(err.Error(), "EYORADAR_TEST_NO_SUCH_VAR") {
		t.Fatalf("err = %v", err)
	}
}

func TestRealertDefault(t *testing.T) {
	cfg, err := Load(writeConfig(t, `
defaults:
  realert: 1h
monitors:
  - name: a
    type: ping
    host: h
  - name: b
    type: ping
    host: h
    realert: 30m
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Monitors[0].Realert.D() != time.Hour {
		t.Errorf("inherited realert = %v", cfg.Monitors[0].Realert.D())
	}
	if cfg.Monitors[1].Realert.D() != 30*time.Minute {
		t.Errorf("explicit realert = %v", cfg.Monitors[1].Realert.D())
	}
}

// TestRetriesExplicitZeroOptsOut: retries follows the Enabled pattern —
// omitted inherits the default, while an explicit 0 is a real choice (a
// flap-sensitive probe recording every blip raw) and must survive a non-zero
// global default.
func TestRetriesExplicitZeroOptsOut(t *testing.T) {
	cfg, err := Load(writeConfig(t, `
defaults:
  retries: 3
monitors:
  - name: inherits
    type: ping
    host: h
  - name: opted-out
    type: ping
    host: h
    retries: 0
  - name: explicit
    type: ping
    host: h
    retries: 1
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Monitors[0].RetryCount(); got != 3 {
		t.Errorf("omitted retries = %d, want the inherited 3", got)
	}
	if got := cfg.Monitors[1].RetryCount(); got != 0 {
		t.Errorf("explicit retries: 0 = %d, want 0 (opt-out must beat the default)", got)
	}
	if got := cfg.Monitors[2].RetryCount(); got != 1 {
		t.Errorf("explicit retries: 1 = %d", got)
	}
}

// TestConsolidatePolicies: the shared primitive is the single authority for
// all-up/any-up/quorum — the badge, the alert engine and the uptime figure all
// resolve through it.
func TestConsolidatePolicies(t *testing.T) {
	ratios := func() []float64 { return []float64{1.0, 0.4, 0.0} }
	if got := ConsolidateRatios("all-up", ratios()); got != 0.0 {
		t.Errorf("all-up = %v, want the worst member", got)
	}
	if got := ConsolidateRatios("any-up", ratios()); got != 1.0 {
		t.Errorf("any-up = %v, want the best member", got)
	}
	if got := ConsolidateRatios("quorum", ratios()); got != 0.4 {
		t.Errorf("quorum = %v, want the worst of the best majority", got)
	}
	// The binary form must agree with the classic up*2 > total rule for every
	// member count the fleet realistically has.
	for total := 1; total <= 7; total++ {
		for up := 0; up <= total; up++ {
			if got, want := ConsolidatedUp("quorum", up, total), up*2 > total; got != want {
				t.Errorf("quorum %d/%d = %v, want %v", up, total, got, want)
			}
			if got, want := ConsolidatedUp("all-up", up, total), up == total; got != want {
				t.Errorf("all-up %d/%d = %v, want %v", up, total, got, want)
			}
			if got, want := ConsolidatedUp("any-up", up, total), up >= 1; got != want {
				t.Errorf("any-up %d/%d = %v, want %v", up, total, got, want)
			}
		}
	}
}

func TestLoadMultiSiteDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, `
site: inside
agents:
  - site: edge
    url: "https://probe-ext"
    token: "tok"
monitors:
  - name: web
    type: ping
    host: h
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Role != "hub" {
		t.Errorf("default role = %q, want hub", cfg.Role)
	}
	if cfg.Consolidation != "all-up" {
		t.Errorf("default consolidation = %q", cfg.Consolidation)
	}
	a := cfg.Agents[0]
	if a.PollInterval.D() != cfg.Defaults.Interval.D() {
		t.Errorf("poll_interval default = %v, want %v", a.PollInterval.D(), cfg.Defaults.Interval.D())
	}
	if a.StaleAfter.D() != 3*a.PollInterval.D() {
		t.Errorf("stale_after default = %v, want 3×poll", a.StaleAfter.D())
	}
}

func TestLoadBackwardCompat(t *testing.T) {
	// A config with no multi-site keys must default to a standalone hub / local.
	cfg, err := Load(writeConfig(t, `
monitors:
  - name: web
    type: ping
    host: h
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Role != "hub" || cfg.Site != "local" || len(cfg.Agents) != 0 {
		t.Errorf("backward-compat defaults: role=%q site=%q agents=%d", cfg.Role, cfg.Site, len(cfg.Agents))
	}
}

func TestMonitorYAMLRoundTrip(t *testing.T) {
	// A monitor with durations must re-parse after MarshalMonitor (durations
	// marshal as unit strings, not raw nanoseconds).
	orig := Monitor{
		Name: "web", Type: "http", URL: "http://h", Method: "GET",
		Interval: Duration(30 * time.Second), Timeout: Duration(5 * time.Second),
		CertExpiryWarn: Duration(336 * time.Hour),
	}
	data, err := MarshalMonitor(orig)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "30000000000") {
		t.Fatalf("duration marshaled as nanoseconds:\n%s", data)
	}
	got, err := ParseMonitor(data)
	if err != nil {
		t.Fatalf("re-parse failed: %v\n%s", err, data)
	}
	if got.Interval.D() != 30*time.Second || got.Timeout.D() != 5*time.Second {
		t.Errorf("durations lost: %+v", got)
	}
}

func TestMonitorEnabledField(t *testing.T) {
	cfg, err := Load(writeConfig(t, `
monitors:
  - name: on1
    type: ping
    host: h
  - name: off1
    type: ping
    host: h
    enabled: false
  - name: on2
    type: ping
    host: h
    enabled: true
`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range cfg.Monitors {
		got[m.Name] = m.IsEnabled()
	}
	if !got["on1"] || got["off1"] || !got["on2"] {
		t.Errorf("enabled = %v (want on1,on2 true; off1 false)", got)
	}
}

func TestDatabasePathToleratesUndefinedVars(t *testing.T) {
	// `-adduser` needs only the database path and must not require runtime
	// secrets like ${SIGNAL_TOKEN} that appear elsewhere in the config.
	path := writeConfig(t, `
database: "/var/lib/eyoradar/eyoradar.db"
alerts:
  sig:
    type: signal
    url: "https://api:${EYORADAR_UNDEFINED_TOKEN}@h/v2/send"
    number: "+336"
    recipients: ["+337"]
monitors:
  - {name: x, type: ping, host: h}
`)
	if _, err := Load(path); err == nil {
		t.Error("Load should fail on the undefined variable")
	}
	db, err := DatabasePath(path)
	if err != nil || db != "/var/lib/eyoradar/eyoradar.db" {
		t.Fatalf("DatabasePath = %q, err = %v", db, err)
	}
}

func TestAlertExpanded(t *testing.T) {
	t.Setenv("EYORADAR_TEST_SIG", "s3cr3t")
	a := Alert{Type: "signal", URL: "https://api:${EYORADAR_TEST_SIG}@h/v2/send", Number: "+33",
		Recipients: []string{"${EYORADAR_TEST_SIG}", "+34"}}
	e := a.Expanded()
	if e.URL != "https://api:s3cr3t@h/v2/send" {
		t.Errorf("url = %q", e.URL)
	}
	if e.Recipients[0] != "s3cr3t" || e.Recipients[1] != "+34" {
		t.Errorf("recipients = %v", e.Recipients)
	}
	// The original is unchanged (Expanded returns a copy).
	if a.URL != "https://api:${EYORADAR_TEST_SIG}@h/v2/send" || a.Recipients[0] != "${EYORADAR_TEST_SIG}" {
		t.Error("Expanded mutated the original")
	}
	// Undefined refs are left literal.
	if got := ExpandEnv("${EYORADAR_TEST_NOPE}"); got != "${EYORADAR_TEST_NOPE}" {
		t.Errorf("undefined var = %q", got)
	}
}

func TestSetMonitorsAllowsEmpty(t *testing.T) {
	c := &Config{}
	c.applyDefaults()
	if err := c.SetMonitors(nil); err != nil {
		t.Errorf("empty monitor set should validate at runtime: %v", err)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name, yaml, wantErr string
	}{
		{"no monitors", `listen: ":1"`, "no monitors"},
		{"unknown field", "monitors:\n  - name: x\n    type: http\n    url: h\n    bogus: 1", "bogus"},
		{"unknown type", "monitors:\n  - name: x\n    type: ftp", `unknown type "ftp"`},
		{"duplicate name", "monitors:\n  - name: x\n    type: ping\n    host: h\n  - name: x\n    type: ping\n    host: h", "duplicate name"},
		{"missing url", "monitors:\n  - name: x\n    type: http", "url is required"},
		{"bad regex", "monitors:\n  - name: x\n    type: http\n    url: h\n    body_regex: '['", "body_regex"},
		{"missing dsn", "monitors:\n  - name: x\n    type: postgres\n    query: q\n    rule: '== 1'", "dsn is required"},
		{"missing rule", "monitors:\n  - name: x\n    type: prometheus\n    url: h\n    metric: up", "rule is required"},
		{"unknown alert ref", "monitors:\n  - name: x\n    type: ping\n    host: h\n    alerts: [nope]", `unknown alert "nope"`},
		{"alert missing url", "alerts:\n  a: {}\nmonitors:\n  - name: x\n    type: ping\n    host: h", "url is required"},
		{"freemobile missing pass", "alerts:\n  a:\n    type: freemobile\n    user: u\nmonitors:\n  - name: x\n    type: ping\n    host: h", "user and pass"},
		{"signal missing recipients", "alerts:\n  a:\n    type: signal\n    url: http://h/v2/send\n    number: \"+336\"\nmonitors:\n  - name: x\n    type: ping\n    host: h", "url, number and recipients"},
		{"bad duration", "monitors:\n  - name: x\n    type: ping\n    host: h\n    interval: fast", "invalid duration"},
		{"bad role", "role: worker\nmonitors:\n  - name: x\n    type: ping\n    host: h", "must be hub or agent"},
		{"bad consolidation", "consolidation: most\nmonitors:\n  - name: x\n    type: ping\n    host: h", "all-up, any-up or quorum"},
		{"agent with agents", "role: agent\nagents:\n  - site: s\n    url: http://h\n    token: t\nmonitors:\n  - name: x\n    type: ping\n    host: h", "cannot declare agents"},
		{"agent missing token", "agents:\n  - site: ext\n    url: http://h\nmonitors:\n  - name: x\n    type: ping\n    host: h", "token is required"},
		{"agent site collision", "site: ext\nagents:\n  - site: ext\n    url: http://h\n    token: t\nmonitors:\n  - name: x\n    type: ping\n    host: h", "duplicate site"},
		{"dns missing query", "monitors:\n  - name: x\n    type: dns\n    rule: 'rows > 0'", "query"},
		{"carp missing keys", "monitors:\n  - name: x\n    type: carp\n    url: https://fw", "api_key and api_secret"},
		{"bgp exporter missing metric", "monitors:\n  - name: x\n    type: bgp\n    source_url: http://h/metrics", "metric is required"},
		{"websocket missing url", "monitors:\n  - name: x\n    type: websocket", "url is required"},
		{"websocket bad scheme", "monitors:\n  - name: x\n    type: websocket\n    url: ftp://h/ws", "scheme must be ws, wss, http or https"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// A websocket probe accepts the http(s) spelling of its url (so a
// probe switched from `type: http` needs no edit), dials ws(s), and shows an
// http(s) link — html/template would neutralize a ws(s) href.
func TestWebSocketURL(t *testing.T) {
	for in, want := range map[string]string{
		"wss://h/spreed":   "wss://h/spreed",
		"https://h/spreed": "wss://h/spreed",
		"http://h:8080/ws": "ws://h:8080/ws",
	} {
		got, err := WebSocketURL(in)
		if err != nil || got != want {
			t.Errorf("WebSocketURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"ftp://h", "wss://", "wss://u:p@h/ws"} {
		if _, err := WebSocketURL(bad); err == nil {
			t.Errorf("WebSocketURL(%q): expected an error", bad)
		}
	}
	m := Monitor{Type: "websocket", URL: "wss://talk.example.com/spreed"}
	if got := m.TargetURL(); got != "https://talk.example.com/spreed" {
		t.Errorf("TargetURL = %q, want the https spelling", got)
	}
	if !IsDeployable("websocket") {
		t.Error("websocket must be deployable: it tests a public endpoint, like http")
	}
}

func TestTimingsValidation(t *testing.T) {
	base := func() Monitor { return Monitor{Name: "site", Type: "http", URL: "https://h"} }
	ok := base()
	ok.Timings, ok.CacheBust = Duration(15*time.Minute), true
	if err := ok.validate(); err != nil {
		t.Errorf("valid timings rejected: %v", err)
	}
	for name, m := range map[string]Monitor{
		"too frequent":         func() Monitor { m := base(); m.Timings = Duration(30 * time.Second); return m }(),
		"negative":             func() Monitor { m := base(); m.Timings = Duration(-time.Minute); return m }(),
		"cache_bust alone":     func() Monitor { m := base(); m.CacheBust = true; return m }(),
		"not an http probe":    {Name: "db", Type: "ping", Host: "h", Timings: Duration(15 * time.Minute)},
		"websocket has no fit": {Name: "ws", Type: "websocket", URL: "wss://h", Timings: Duration(15 * time.Minute)},
	} {
		if err := m.validate(); err == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
	// The options survive the YAML round trip the probe store relies on.
	data, _ := MarshalMonitor(ok)
	got, err := ParseMonitor(data)
	if err != nil || got.Timings.D() != 15*time.Minute || !got.CacheBust {
		t.Errorf("round trip: %+v, %v\n%s", got, err, data)
	}
}

func TestHubWatchValidation(t *testing.T) {
	const agent = "role: agent\nhub_url: \"https://hub\"\nagent_token: \"t\"\n"
	cfg, err := Load(writeConfig(t, agent+"hub_watch:\n  after: 5m\n  alerts: [signal]\n"))
	if err != nil || cfg.HubWatch.After.D() != 5*time.Minute || cfg.HubWatch.Alerts[0] != "signal" {
		t.Fatalf("valid hub_watch: %+v, %v", cfg, err)
	}
	// Shorter than a hub restart, it would alert on every deploy.
	for _, after := range []string{"30s", "-1m"} {
		if _, err := Load(writeConfig(t, agent+"hub_watch:\n  after: "+after+"\n")); err == nil {
			t.Errorf("after %s: want a validation error", after)
		}
	}
}
