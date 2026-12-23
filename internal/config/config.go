// Package config loads and validates the eyoRadar YAML configuration.
package config

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration wraps time.Duration so YAML values like "30s" or "720h" parse.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	v, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", node.Value, err)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) D() time.Duration { return time.Duration(d) }

// ParseDuration parses a unit string (e.g. "30s") into a Duration; "" is zero.
// Used to read durations stored as strings in the managed-settings tables.
func ParseDuration(s string) (Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	return Duration(d), err
}

// MarshalYAML renders a Duration as a unit string (e.g. "30s"), so a monitor
// re-marshaled for database storage round-trips through UnmarshalYAML.
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

type Config struct {
	Listen    string   `yaml:"listen"`
	Database  string   `yaml:"database"`
	Retention Duration `yaml:"retention"`
	SiteTitle string   `yaml:"site_title"`
	// Description is a one-line project description shown under the title on the
	// public pages (landing, status pages). Managed config, editable in /admin.
	Description string           `yaml:"description,omitempty"`
	Defaults    Defaults         `yaml:"defaults"`
	Alerts      map[string]Alert `yaml:"alerts"`
	// AlertRoutes route the alerts of a whole category, or of one group in it,
	// to extra channels (a client's probes to the client's Slack) — without an
	// `alerts:` list on every probe. Managed config, like Alerts.
	AlertRoutes []AlertRoute `yaml:"alert_routes,omitempty"`
	Monitors    []Monitor    `yaml:"monitors"`

	// Multi-site (all optional; absent = classic single-instance eyoRadar).
	Role          string  `yaml:"role"`          // hub (default) | agent
	Site          string  `yaml:"site"`          // label for this instance's own results; default "local"
	AgentToken    string  `yaml:"agent_token"`   // bearer token protecting GET /api/results (enables the endpoint)
	Agents        []Agent `yaml:"agents"`        // hub only: agents to poll and consolidate
	Consolidation string  `yaml:"consolidation"` // all-up (default) | any-up | quorum

	// PublicURL is this node's own base URL (e.g. https://eyoradar.example.com);
	// when set, alert messages this node sends link back to it, so an alert names
	// the node it came from. Node identity — never seeded/exported.
	PublicURL string `yaml:"public_url"`
	// HeartbeatURL is an external dead-man's-switch (healthchecks.io-style) this
	// node pings on an interval while alive; if the pings stop, that independent
	// watcher raises the "eyoRadar itself is down" alert. Node identity.
	HeartbeatURL string `yaml:"heartbeat_url"`
	// SecureCookies forces the session cookie's Secure flag; otherwise it is set
	// automatically when public_url is https. Node identity.
	SecureCookies bool `yaml:"secure_cookies"`
	// HubURL, on an agent, is its master's base URL. The agent checks in there
	// on an interval to pull the probes the master has assigned to its site (and,
	// later, to sense whether the master is alive). Node identity, agent side.
	HubURL string `yaml:"hub_url"`
	// HubWatch, on an agent, alerts when the hub stops answering its check-ins:
	// the hub owns alerting, so nothing else would say it is gone. On by
	// default wherever hub_url is set. Node identity, agent side.
	HubWatch HubWatch `yaml:"hub_watch,omitempty"`

	// Services group probes across sites into logical targets; consolidation and
	// divergence alerts operate on them. Like everything below, the database is
	// authoritative at runtime — the file only seeds an empty database (and is
	// what `-export` writes, so a snapshot can bootstrap another node).
	Services []Service `yaml:"services,omitempty"`

	// StatusPages are the public /status/{slug} pages.
	StatusPages []StatusPage `yaml:"status_pages,omitempty"`

	// AutoServiceByName derives a service for every probe name seen at 2+ sites,
	// so same-named probes across nodes consolidate without manual services.
	AutoServiceByName bool `yaml:"auto_service_by_name,omitempty"`

	// Split retention for stats and the alert history. Zero falls back to
	// Retention (which is node identity, not managed config).
	ResultsRetention   Duration `yaml:"results_retention,omitempty"`
	IncidentsRetention Duration `yaml:"incidents_retention,omitempty"`
	// SuccessRetention trims raw ok=1 rows earlier than ResultsRetention (they
	// serve no view past a few weeks, yet are nearly all of the database). Raw
	// failures — the SLA evidence — always keep the full ResultsRetention, and
	// the hourly counters behind every uptime figure are never trimmed by this.
	SuccessRetention Duration `yaml:"success_retention,omitempty"`
}

// Service is a logical target aggregating probe members across sites (e.g. one
// internal probe plus one or more external probes for the same service).
type Service struct {
	Name    string          `yaml:"name"`
	Title   string          `yaml:"title,omitempty"`
	Members []ServiceMember `yaml:"members,omitempty"`
	// Auto services are derived at runtime from same-named probes: never
	// persisted, never exported (they are re-derived on the target anyway).
	Auto bool `yaml:"-"`
}

// deployableTypes are the only probe types a master may push to an external
// agent. They test network-reachable services and — unlike postgres, oracle,
// redis, carp, bgp, prometheus or elasticsearch — carry no database credentials,
// API keys or internal-infrastructure coupling that must not leave the trust
// boundary. Enforced by the master (assignment) and the agent (it refuses the
// rest): defence in depth.
var deployableTypes = map[string]bool{
	"http": true, "websocket": true, "imap": true, "smtp": true, "pop": true, "ping": true, "tcp": true,
}

// IsDeployable reports whether a probe of this type may be deployed to an agent.
func IsDeployable(typ string) bool { return deployableTypes[typ] }

// ServiceMember references one probe at one site.
type ServiceMember struct {
	Site    string `yaml:"site"`
	Monitor string `yaml:"monitor"`
}

// StatusPage is a public status page: an ordered set of services and probes
// published at /status/{slug}.
type StatusPage struct {
	Slug     string   `yaml:"slug"`
	Title    string   `yaml:"title,omitempty"`
	Default  bool     `yaml:"default,omitempty"`
	Services []string `yaml:"services,omitempty"`
	Monitors []string `yaml:"monitors,omitempty"`
}

// Agent is a remote eyoRadar instance polled by a hub. The hub tags the ingested
// results with Site and consolidates them with its own.
type Agent struct {
	Site         string   `yaml:"site"`                    // site label the hub tags these results with
	URL          string   `yaml:"url"`                     // base URL, e.g. https://probe-ext.example.com
	Token        string   `yaml:"token"`                   // bearer token sent to the agent's /api/results
	PollInterval Duration `yaml:"poll_interval,omitempty"` // default: defaults.interval
	StaleAfter   Duration `yaml:"stale_after,omitempty"`   // default: 3 × poll_interval
}

// HubWatch tunes an agent's watch on its hub. It stays quiet on purpose: a hub
// restart (a deploy) is shorter than After, an outage sends one message when it
// is confirmed and one when it ends, never a reminder.
type HubWatch struct {
	Disabled bool     `yaml:"disabled,omitempty"`
	After    Duration `yaml:"after,omitempty"`  // unreachable this long before the alert; default 3m
	Alerts   []string `yaml:"alerts,omitempty"` // default: defaults.alerts
}

type Defaults struct {
	Interval         Duration `yaml:"interval,omitempty"`
	Timeout          Duration `yaml:"timeout,omitempty"`
	FailureThreshold int      `yaml:"failure_threshold,omitempty"`
	Retries          int      `yaml:"retries,omitempty"`
	Realert          Duration `yaml:"realert,omitempty"` // 0 = no reminder while down
	Alerts           []string `yaml:"alerts,omitempty"`
}

// Alert is a named notifier. Type "" (default) means a shoutrrr URL;
// type "freemobile" uses the Free Mobile SMS API with User/Pass;
// type "signal" posts to a signal-cli-rest-api /v2/send endpoint;
// type "slack" posts with a bot token (Pass, xoxb-…) to channel IDs (Recipients).
type Alert struct {
	Type string `yaml:"type,omitempty"`
	URL  string `yaml:"url,omitempty"`
	User string `yaml:"user,omitempty"`
	Pass string `yaml:"pass,omitempty"`
	// signal
	Number     string   `yaml:"number,omitempty"`     // sender number registered on the gateway
	Recipients []string `yaml:"recipients,omitempty"` // destination numbers; slack: channel IDs
	// FallbackURLs are alternate gateway endpoints tried in order when the
	// primary URL fails, for a highly-available Signal gateway (each an
	// independent signal-cli-rest-api device of the same account). signal only.
	FallbackURLs []string `yaml:"fallback_urls,omitempty"`
}

// Monitor is a flat struct holding every type's fields. yaml tags carry
// omitempty so a monitor re-marshals to a minimal YAML document (used when
// probes are stored in / edited from the database); strict decoding on load is
// unaffected.
type Monitor struct {
	Name             string   `yaml:"name"`
	Category         string   `yaml:"category,omitempty"` // optional top-level dashboard tab (e.g. clients); empty = default tab
	Group            string   `yaml:"group,omitempty"`    // optional; groups monitors within a category
	Type             string   `yaml:"type"`               // http|websocket|postgres|oracle|ping|tcp|redis|elasticsearch|prometheus|smtp|imap|pop|dns|carp|bgp
	Interval         Duration `yaml:"interval,omitempty"`
	Timeout          Duration `yaml:"timeout,omitempty"`
	FailureThreshold int      `yaml:"failure_threshold,omitempty"`
	// Retries re-runs a failing check immediately before recording it, so a
	// transient blip (a flaky resolver, a dropped packet) does not land in the
	// history as downtime. A pointer, like Enabled: omitted = inherit
	// defaults.retries, while an explicit 0 disables retries for this probe
	// (a flap-sensitive check may need every blip recorded raw).
	Retries *int     `yaml:"retries,omitempty"`
	Realert Duration `yaml:"realert,omitempty"` // reminder interval while down; 0 = inherit / disabled
	Alerts  []string `yaml:"alerts,omitempty"`
	Enabled *bool    `yaml:"enabled,omitempty"` // omitted = enabled; false = imported disabled

	// http (url, headers and cert_expiry_warn also used by websocket)
	URL            string            `yaml:"url,omitempty"` // also used by prometheus
	Method         string            `yaml:"method,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty"`
	ExpectStatus   int               `yaml:"expect_status,omitempty"` // 0 = any 2xx
	BodyRegex      string            `yaml:"body_regex,omitempty"`
	CertExpiryWarn Duration          `yaml:"cert_expiry_warn,omitempty"` // warn (not fail) this long before expiry; 0 = disabled
	// Timings, on an http probe, adds a detailed web-performance measurement at
	// this interval, apart from the availability check: a fresh connection
	// broken down into DNS, connect, TLS, server time and transfer, with the
	// whole page read. 0 = disabled. It never affects status or uptime.
	Timings Duration `yaml:"timings,omitempty"`
	// CacheBust appends a unique query parameter to each timing measurement so
	// it reaches the application instead of a cache (Varnish, CDN, page cache).
	CacheBust bool `yaml:"cache_bust,omitempty"`
	// Vitals, on an http probe, asks the external lab worker (the separate
	// pagespeed project) to load the page in a real browser at this interval
	// and report its Core Web Vitals — LCP, CLS — and what weighs on them: page
	// weight, images, images without dimensions. 0 = disabled. Hub-side only:
	// never sent to agents, never part of status or uptime.
	Vitals Duration `yaml:"vitals,omitempty"`

	// postgres / oracle
	DSN   string `yaml:"dsn,omitempty"`
	Query string `yaml:"query,omitempty"`
	Rule  string `yaml:"rule,omitempty"` // also used by prometheus

	// ping / tcp / redis / smtp / imap / pop / dns / bgp
	Host       string `yaml:"host,omitempty"`
	Count      int    `yaml:"count,omitempty"`
	Privileged bool   `yaml:"privileged,omitempty"`
	Port       int    `yaml:"port,omitempty"`     // required for tcp; redis default 6379; per-type defaults otherwise
	Password   string `yaml:"password,omitempty"` // redis/imap/pop; empty = no AUTH

	// prometheus / bgp (exporter mode)
	Metric string            `yaml:"metric,omitempty"`
	Labels map[string]string `yaml:"labels,omitempty"`

	// elasticsearch
	Index          string `yaml:"index,omitempty"`
	TimestampField string `yaml:"timestamp_field,omitempty"` // freshness = hours since max(this field)

	// smtp / imap / pop (mail probes)
	StartTLS     bool   `yaml:"starttls,omitempty"`      // smtp: upgrade with STARTTLS
	SMTPS        bool   `yaml:"smtps,omitempty"`         // smtp: implicit TLS (port 465)
	TLS          bool   `yaml:"tls,omitempty"`           // imap/pop: implicit TLS (993 / 995)
	Username     string `yaml:"username,omitempty"`      // imap/pop: optional real login check
	ExpectBanner string `yaml:"expect_banner,omitempty"` // smtp: regex asserted against the 220 banner

	// dns
	RecordType string `yaml:"record_type,omitempty"` // A, AAAA, MX, TXT, NS, CNAME, SOA, PTR ...
	Protocol   string `yaml:"protocol,omitempty"`    // udp (default) | tcp

	// carp (OPNsense) / bgp
	APIKey      string `yaml:"api_key,omitempty"`
	APISecret   string `yaml:"api_secret,omitempty"`
	Insecure    bool   `yaml:"insecure,omitempty"`     // carp, http: skip TLS verification (self-signed, expired, name mismatch)
	VHID        int    `yaml:"vhid,omitempty"`         // carp: filter one VHID; 0 = all
	ExpectState string `yaml:"expect_state,omitempty"` // carp: MASTER|BACKUP|any-consistent; bgp: default Established
	Peer        string `yaml:"peer,omitempty"`         // bgp: neighbor IP
	LocalAS     int    `yaml:"local_as,omitempty"`     // bgp: local ASN (iBGP if == peer_as)
	PeerAS      int    `yaml:"peer_as,omitempty"`      // bgp: peer ASN
	Mode        string `yaml:"mode,omitempty"`         // bgp: exporter (default) | active
	SourceURL   string `yaml:"source_url,omitempty"`   // bgp: exporter /metrics or API URL
}

var monitorTypes = map[string]bool{
	"http": true, "websocket": true, "postgres": true, "oracle": true, "ping": true, "prometheus": true, "redis": true,
	"elasticsearch": true, "smtp": true, "imap": true, "pop": true, "dns": true, "carp": true, "bgp": true, "tcp": true,
}

// envRe matches ${VAR} only; a bare $ is left alone so regex rules like
// "~ ^OPEN$" survive expansion.
var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnv replaces ${VAR} references with the environment value, leaving
// undefined references literal. Used for managed config edited in the admin UI
// (alerts, agents), so ${SIGNAL_TOKEN} works there as it does in the YAML file.
func ExpandEnv(s string) string {
	return envRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := os.LookupEnv(m[2 : len(m)-1]); ok {
			return v
		}
		return m
	})
}

// Expanded returns a copy of the alert with ${VAR} references expanded.
func (a Alert) Expanded() Alert {
	a.URL, a.User, a.Pass = ExpandEnv(a.URL), ExpandEnv(a.User), ExpandEnv(a.Pass)
	a.Number = ExpandEnv(a.Number)
	if len(a.Recipients) > 0 {
		rs := make([]string, len(a.Recipients))
		for i, r := range a.Recipients {
			rs[i] = ExpandEnv(r)
		}
		a.Recipients = rs
	}
	if len(a.FallbackURLs) > 0 {
		us := make([]string, len(a.FallbackURLs))
		for i, u := range a.FallbackURLs {
			us[i] = ExpandEnv(u)
		}
		a.FallbackURLs = us
	}
	return a
}

func expandEnv(data []byte) ([]byte, error) {
	var missing []string
	out := envRe.ReplaceAllFunc(data, func(m []byte) []byte {
		name := string(m[2 : len(m)-1])
		v, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
			return m
		}
		return []byte(v)
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("undefined environment variables: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// Load reads, expands ${ENV_VAR} references, decodes (strict), applies
// defaults and validates the config.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	expanded, err := expandEnv(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.Database == "" {
		c.Database = "eyoradar.db"
	}
	if c.Retention == 0 {
		c.Retention = Duration(365 * 24 * time.Hour) // 1 year — SLA/legal evidence by default
	}
	if c.SuccessRetention == 0 {
		c.SuccessRetention = Duration(30 * 24 * time.Hour) // raw successes: 30 days is plenty
	}
	if c.SiteTitle == "" {
		c.SiteTitle = DefaultSiteTitle
	}
	if c.Role == "" {
		c.Role = "hub"
	}
	if c.Site == "" {
		c.Site = "local"
	}
	if c.Consolidation == "" {
		c.Consolidation = "all-up"
	}
	if c.Defaults.Interval == 0 {
		c.Defaults.Interval = Duration(60 * time.Second)
	}
	if c.Defaults.Timeout == 0 {
		c.Defaults.Timeout = Duration(10 * time.Second)
	}
	if c.Defaults.FailureThreshold == 0 {
		c.Defaults.FailureThreshold = 3
	}
	for i := range c.Agents {
		a := &c.Agents[i]
		if a.PollInterval == 0 {
			a.PollInterval = c.Defaults.Interval
		}
		if a.StaleAfter == 0 {
			a.StaleAfter = Duration(3 * a.PollInterval.D())
		}
	}
	for i := range c.AlertRoutes { // canonical selectors before probes resolve them
		if m, err := NormalizeMatch(c.AlertRoutes[i].Match); err == nil {
			c.AlertRoutes[i].Match = m
		}
	}
	for i := range c.Monitors {
		m := &c.Monitors[i]
		if m.Interval == 0 {
			m.Interval = c.Defaults.Interval
		}
		if m.Timeout == 0 {
			m.Timeout = c.Defaults.Timeout
		}
		if m.FailureThreshold == 0 {
			m.FailureThreshold = c.Defaults.FailureThreshold
		}
		if m.Retries == nil {
			v := c.Defaults.Retries
			m.Retries = &v
		}
		if m.Realert == 0 {
			m.Realert = c.Defaults.Realert
		}
		if m.Alerts == nil { // an explicit list, even [], is the probe's own choice
			m.Alerts = c.routedAlerts(m.Category, m.Group)
		}
		if m.Type == "ping" && m.Count == 0 {
			m.Count = 3
		}
		if m.Type == "http" && m.Method == "" {
			m.Method = "GET"
		}
		if m.Type == "dns" {
			if m.RecordType == "" {
				m.RecordType = "A"
			}
			if m.Protocol == "" {
				m.Protocol = "udp"
			}
		}
		if m.Type == "bgp" {
			if m.Mode == "" {
				m.Mode = "exporter"
			}
			if m.ExpectState == "" {
				m.ExpectState = "Established"
			}
		}
		if m.Type == "carp" && m.ExpectState == "" {
			m.ExpectState = "any-consistent"
		}
	}
}

func (c *Config) Validate() error {
	switch c.Role {
	case "hub", "agent":
	default:
		return fmt.Errorf("role %q: must be hub or agent", c.Role)
	}
	switch c.Consolidation {
	case "all-up", "any-up", "quorum":
	default:
		return fmt.Errorf("consolidation %q: must be all-up, any-up or quorum", c.Consolidation)
	}
	if c.Role == "agent" && len(c.Agents) > 0 {
		return fmt.Errorf("role agent cannot declare agents (only a hub polls agents)")
	}
	seenSite := map[string]bool{c.Site: true}
	for i := range c.Agents {
		a := &c.Agents[i]
		if a.Site == "" {
			return fmt.Errorf("agent #%d: site is required", i+1)
		}
		if a.URL == "" {
			return fmt.Errorf("agent %q: url is required", a.Site)
		}
		if a.Token == "" {
			return fmt.Errorf("agent %q: token is required", a.Site)
		}
		if seenSite[a.Site] {
			return fmt.Errorf("agent %q: duplicate site (collides with this instance or another agent)", a.Site)
		}
		seenSite[a.Site] = true
	}
	for name, a := range c.Alerts {
		switch a.Type {
		case "", "shoutrrr":
			if a.URL == "" {
				return fmt.Errorf("alert %q: url is required", name)
			}
		case "freemobile":
			if a.User == "" || a.Pass == "" {
				return fmt.Errorf("alert %q: user and pass are required for type freemobile", name)
			}
		case "signal":
			if a.URL == "" || a.Number == "" || len(a.Recipients) == 0 {
				return fmt.Errorf("alert %q: url, number and recipients are required for type signal", name)
			}
		default:
			return fmt.Errorf("alert %q: unknown type %q (supported: shoutrrr, freemobile, signal)", name, a.Type)
		}
	}
	// An agent may legitimately start with no local monitors when its probes are
	// pushed by a master (hub_url) or managed live from the admin UI; only a
	// standalone/hub node with nothing to check is a misconfiguration.
	if len(c.Monitors) == 0 && c.HubURL == "" && c.AgentToken == "" {
		return fmt.Errorf("no monitors defined")
	}
	if a := c.HubWatch.After.D(); a != 0 && a < time.Minute {
		return fmt.Errorf("hub_watch.after %s: at least 1m, or a hub restart would alert", a)
	}
	if err := c.validateRoutes(); err != nil {
		return err
	}
	return c.validateMonitors()
}

// validateMonitors checks the monitor set (names unique, each valid, alert refs
// defined). It does not require the set to be non-empty, so it also serves the
// runtime path where an admin may have removed every probe.
func (c *Config) validateMonitors() error {
	seen := map[string]bool{}
	for i := range c.Monitors {
		m := &c.Monitors[i]
		if m.Name == "" {
			return fmt.Errorf("monitor #%d: name is required", i+1)
		}
		if r := m.Retries; r != nil && (*r < 0 || *r > MaxRetries) {
			return fmt.Errorf("monitor %q: retries must be between 0 and %d", m.Name, MaxRetries)
		}
		if seen[m.Name] {
			return fmt.Errorf("monitor %q: duplicate name", m.Name)
		}
		seen[m.Name] = true
		if err := m.validate(); err != nil {
			return fmt.Errorf("monitor %q: %w", m.Name, err)
		}
		for _, a := range m.Alerts {
			if _, ok := c.Alerts[a]; !ok {
				return fmt.Errorf("monitor %q: unknown alert %q (defined alerts: %s)",
					m.Name, a, strings.Join(alertNames(c.Alerts), ", "))
			}
		}
	}
	return nil
}

// IsEnabled reports whether the monitor is enabled (omitted enabled = true).
func (m Monitor) IsEnabled() bool { return m.Enabled == nil || *m.Enabled }

// MaxRetries caps per-check retries. The single authority for the bound: the
// config validator, the settings validator and the admin templates all read it.
const MaxRetries = 5

// RetryCount returns the effective number of retries (0 while unset — before
// applyDefaults has resolved the inherit).
func (m Monitor) RetryCount() int {
	if m.Retries == nil {
		return 0
	}
	return *m.Retries
}

// TargetURL returns the probe's target as a clickable URL, or "" when the
// target is not one (a DSN, a host:port or a DNS query). http and prometheus
// probes both dial a real http(s) endpoint; a websocket endpoint is shown in
// its http(s) spelling, since a browser (and html/template) refuse ws(s) links.
func (m Monitor) TargetURL() string {
	switch m.Type {
	case "http", "prometheus":
		return m.URL
	case "websocket":
		u, err := url.Parse(m.URL)
		if err != nil {
			return ""
		}
		switch u.Scheme {
		case "ws":
			u.Scheme = "http"
		case "wss":
			u.Scheme = "https"
		}
		return u.String()
	}
	return ""
}

// WebSocketURL normalizes a websocket probe's url to the ws(s) scheme the
// client dials. The http(s) spelling is accepted too, so switching a probe
// from `type: http` needs no url edit.
func WebSocketURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	switch u.Scheme {
	case "ws", "wss":
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("url %q: scheme must be ws, wss, http or https", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("url %q: missing host", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("url %q: credentials in the url are not allowed (use headers)", raw)
	}
	return u.String(), nil
}

// DefaultSiteTitle is the stock site_title applied when none is configured;
// a differing value means the operator has white-labeled the instance.
const DefaultSiteTitle = "eyoRadar Status"

// ConsolidateRatios folds per-member availability ratios (each 0..1) into a
// service-level ratio under the consolidation policy: all-up takes the worst
// member (any member failing takes the service down), any-up the best (one
// member is enough), and quorum the worst member of the best majority.
//
// This is the single authority for the policy semantics — the live badge, the
// alert engine and the historical uptime figure all resolve through it (the
// binary callers via ConsolidatedUp), so they can never tell different stories.
func ConsolidateRatios(policy string, ratios []float64) float64 {
	sort.Sort(sort.Reverse(sort.Float64Slice(ratios))) // best first
	switch policy {
	case "any-up":
		return ratios[0]
	case "quorum":
		return ratios[len(ratios)/2] // majority: (n/2)+1 members, so index n/2
	default: // all-up
		return ratios[len(ratios)-1]
	}
}

// ConsolidatedUp is the binary form of ConsolidateRatios: whether a service
// with up of total reporting members counts as up under the policy. It is
// implemented THROUGH the ratio form so the two can never diverge.
func ConsolidatedUp(policy string, up, total int) bool {
	if total == 0 {
		return false
	}
	ratios := make([]float64, total)
	for i := 0; i < up; i++ {
		ratios[i] = 1
	}
	return ConsolidateRatios(policy, ratios) == 1
}

// DatabasePath returns just the database path from a config file, tolerating
// undefined ${VAR} references (unlike Load). This lets `eyoradar -adduser` work
// before runtime secrets (e.g. ${SIGNAL_TOKEN}) are present in the environment,
// since it only needs the SQLite file — not the alert config.
func DatabasePath(path string) (string, error) {
	database, _, err := NodeDatabase(path)
	return database, err
}

// NodeDatabase is DatabasePath plus the site label this node's own results
// carry, for commands that write measurements.
func NodeDatabase(path string) (database, site string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	expanded := envRe.ReplaceAllFunc(raw, func(m []byte) []byte {
		if v, ok := os.LookupEnv(string(m[2 : len(m)-1])); ok {
			return []byte(v)
		}
		return m // leave undefined references literal
	})
	var c struct {
		Database string `yaml:"database"`
		Site     string `yaml:"site"`
	}
	if err := yaml.Unmarshal(expanded, &c); err != nil {
		return "", "", fmt.Errorf("%s: %w", path, err)
	}
	if c.Database == "" {
		c.Database = "eyoradar.db"
	}
	if c.Site == "" {
		c.Site = "local"
	}
	return c.Database, c.Site, nil
}

// ParseMonitor decodes a single monitor from a YAML document (strict), with no
// defaults applied. Used by the runtime probe store / admin editor.
func ParseMonitor(data []byte) (Monitor, error) {
	var m Monitor
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return Monitor{}, err
	}
	return m, nil
}

// MarshalMonitor renders a monitor to a minimal YAML document (omitempty tags).
func MarshalMonitor(m Monitor) ([]byte, error) { return yaml.Marshal(m) }

// SetMonitors replaces the monitor set (e.g. loaded from the database), applies
// per-monitor defaults from c.Defaults, and validates it. The set may be empty.
func (c *Config) SetMonitors(ms []Monitor) error {
	c.Monitors = ms
	c.applyDefaults()
	if err := c.validateRoutes(); err != nil {
		return err
	}
	return c.validateMonitors()
}

// MinVitals is the shortest Core Web Vitals interval: a lab run loads the page
// three times in a throttled browser — a trend sample, not a check.
const MinVitals = 15 * time.Minute

// MinTimings is the shortest timing interval: a detailed measurement is a cold
// full-page fetch, meant to sample a trend, not to hammer the target.
const MinTimings = time.Minute

func (m *Monitor) validate() error {
	if !monitorTypes[m.Type] {
		return fmt.Errorf("unknown type %q (supported: http, websocket, postgres, oracle, ping, tcp, prometheus, redis, elasticsearch, smtp, imap, pop, dns, carp, bgp)", m.Type)
	}
	if m.Type != "http" && (m.Timings != 0 || m.CacheBust) {
		return fmt.Errorf("timings and cache_bust apply to http probes only")
	}
	if m.Timings != 0 && m.Timings.D() < MinTimings {
		return fmt.Errorf("timings %s: must be at least %s (or 0 to disable)", m.Timings.D(), MinTimings)
	}
	if m.Type != "http" && m.Vitals != 0 {
		return fmt.Errorf("vitals apply to http probes only")
	}
	if m.Vitals != 0 && m.Vitals.D() < MinVitals {
		return fmt.Errorf("vitals %s: must be at least %s (or 0 to disable)", m.Vitals.D(), MinVitals)
	}
	if m.CacheBust && m.Timings == 0 {
		return fmt.Errorf("cache_bust needs timings (it only applies to the timing measurement)")
	}
	switch m.Type {
	case "http":
		if m.URL == "" {
			return fmt.Errorf("url is required")
		}
		if m.BodyRegex != "" {
			if _, err := regexp.Compile(m.BodyRegex); err != nil {
				return fmt.Errorf("body_regex: %w", err)
			}
		}
	case "websocket":
		if m.URL == "" {
			return fmt.Errorf("url is required")
		}
		if _, err := WebSocketURL(m.URL); err != nil {
			return err
		}
	case "postgres", "oracle":
		if m.DSN == "" {
			return fmt.Errorf("dsn is required")
		}
		if m.Query == "" {
			return fmt.Errorf("query is required")
		}
		if m.Rule == "" {
			return fmt.Errorf("rule is required")
		}
	case "ping", "redis", "smtp", "imap", "pop":
		if m.Host == "" {
			return fmt.Errorf("host is required")
		}
	case "tcp":
		if m.Host == "" {
			return fmt.Errorf("host is required")
		}
		if m.Port < 1 || m.Port > 65535 {
			return fmt.Errorf("port is required (1-65535)")
		}
	case "dns":
		if m.Query == "" {
			return fmt.Errorf("query (the name to resolve) is required")
		}
		if m.Rule == "" {
			return fmt.Errorf("rule is required")
		}
		switch m.Protocol {
		case "udp", "tcp":
		default:
			return fmt.Errorf("protocol %q: must be udp or tcp", m.Protocol)
		}
	case "carp":
		if m.URL == "" {
			return fmt.Errorf("url is required")
		}
		if m.APIKey == "" || m.APISecret == "" {
			return fmt.Errorf("api_key and api_secret are required")
		}
		switch m.ExpectState {
		case "MASTER", "BACKUP", "any-consistent":
		default:
			return fmt.Errorf("expect_state %q: must be MASTER, BACKUP or any-consistent", m.ExpectState)
		}
	case "bgp":
		switch m.Mode {
		case "exporter":
			if m.SourceURL == "" {
				return fmt.Errorf("source_url is required in exporter mode")
			}
			if m.Metric == "" {
				return fmt.Errorf("metric is required in exporter mode")
			}
		case "active":
			if m.Host == "" {
				return fmt.Errorf("host is required in active mode")
			}
		default:
			return fmt.Errorf("mode %q: must be exporter or active", m.Mode)
		}
	case "prometheus":
		if m.URL == "" {
			return fmt.Errorf("url is required")
		}
		if m.Metric == "" {
			return fmt.Errorf("metric is required")
		}
		if m.Rule == "" {
			return fmt.Errorf("rule is required")
		}
	case "elasticsearch":
		if m.URL == "" {
			return fmt.Errorf("url is required")
		}
		if m.Index == "" {
			return fmt.Errorf("index is required")
		}
		if m.TimestampField == "" {
			return fmt.Errorf("timestamp_field is required")
		}
		if m.Rule == "" {
			return fmt.Errorf("rule is required")
		}
	}
	return nil
}

func alertNames(m map[string]Alert) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
