// Package web serves the status page: templates + HTMX fragments, all
// embedded in the binary.
package web

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

//go:embed all:templates static
var content embed.FS

const (
	tickCount     = 50  // results per uptime bar
	tickGroup     = 2   // results per bar drawn: the worst one shows
	historyCount  = 100 // rows on the detail page
	incidentCount = 20
)

// siteInfo is one site the status page consolidates over: the instance's own
// site plus every polled agent. staleAfter is 0 for the local site (never stale).
type siteInfo struct {
	name       string
	staleAfter time.Duration
}

// siteList returns the sites this node consolidates over — its own plus every
// configured agent — recomputed live from the current effective config.
func (s *Server) siteList() []siteInfo {
	cfg := s.conf()
	sites := []siteInfo{{name: cfg.Site}} // local site first, never stale
	for _, a := range cfg.Agents {
		sites = append(sites, siteInfo{name: a.Site, staleAfter: a.StaleAfter.D()})
	}
	return sites
}

func (s *Server) multiSiteNow() bool { return len(s.siteList()) > 1 }

// ProbeAdmin is the runtime probe manager the admin UI drives. The registry in
// main implements it; it is nil in tests that don't exercise probe CRUD.
type ProbeAdmin interface {
	List() []config.Monitor               // live monitor set
	Raw(name string) (string, bool, bool) // yaml, enabled, ok
	// Apply parses, validates, persists and reconciles a probe. renameFrom, when
	// set and different from the document's name, renames that existing probe
	// (carrying its history) instead of creating a second one.
	Apply(yamlText, renameFrom string) error
	SetEnabled(name string, on bool) error
	Delete(name string) error
	Reload() error // rebuild the effective config from the DB and reconcile
}

type Server struct {
	conf            func() *config.Config // live effective-config snapshot
	st              *store.Store
	probes          ProbeAdmin
	perfReset       func(monitor, by string) error                            // restarts a probe's drift reference (nil: none wired)
	maintAnnounce   func(monitor, title, message string, facts ...alert.Fact) // maintenance windows (hub only; nil: none)
	maintChanged    func()                                                    // refreshes the engine after a window changes
	maintActive     func(monitor string, t time.Time) bool                    // the engine's view: is a probe under maintenance
	version         string                                                    // running release, for the footer
	vitalsObs       func(site, profile string, m config.Monitor) error        // lab vitals drift (hub only)
	vitalsMu        sync.Mutex                                                // one page assignment at a time
	logins          *loginLimiter                                             // throttles /login: see loginlimit.go
	allowFraming    bool                                                      // the demo only: its pages are checked at phone width in an iframe
	mux             *http.ServeMux
	indexTmpl       *template.Template
	monTmpl         *template.Template
	nodeTmpl        *template.Template
	loginTmpl       *template.Template
	homeTmpl        *template.Template
	settingsTmpl    *template.Template
	alertsTmpl      *template.Template
	perfAdminTmpl   *template.Template
	tokensTmpl      *template.Template
	alertFormTmpl   *template.Template
	agentsTmpl      *template.Template
	agentFormTmpl   *template.Template
	usersTmpl       *template.Template
	probesTmpl      *template.Template
	probeFormTmpl   *template.Template
	servicesTmpl    *template.Template
	serviceEditTmpl *template.Template
	svcDetailTmpl   *template.Template
	statusTmpl      *template.Template
	pagesTmpl       *template.Template
	pageEditTmpl    *template.Template
	slaTmpl         *template.Template
	embeds          embedCache // status modules, computed once per period
	embedTmpl       *template.Template
	embedsTmpl      *template.Template
	embedEditTmpl   *template.Template
}

// New builds the status server. conf returns the current effective config
// (rebuilt from the database as settings/probes/agents change); admin drives
// runtime probe CRUD (nil in tests that don't exercise it).
func New(conf func() *config.Config, st *store.Store, admin ProbeAdmin) (*Server, error) {
	s := &Server{conf: conf, st: st, probes: admin, mux: http.NewServeMux(), logins: newLoginLimiter()}
	cfg := conf() // node identity (AgentToken) is static; read once for routing

	funcs := template.FuncMap{
		"fmtLatency":  fmtLatency,
		"seg":         url.PathEscape, // a name inside a path: it may hold / ? or #
		"join":        strings.Join,
		"maxRetries":  func() int { return config.MaxRetries },
		"uptimeLevel": uptimeLevel,
		"perfPhases":  func() []perfPhase { return perfPhases },
		"paramDur":    fmtParamDur,
		"bytes":       fmtBytes,
		"alertTarget": alertTarget,
	}
	var err error
	s.indexTmpl, err = template.New("").Funcs(funcs).ParseFS(content,
		"templates/layout.tmpl", "templates/index.tmpl", "templates/_monitors.tmpl")
	if err != nil {
		return nil, err
	}
	s.monTmpl, err = template.New("").Funcs(funcs).ParseFS(content,
		"templates/layout.tmpl", "templates/monitor.tmpl", "templates/_detail.tmpl")
	if err != nil {
		return nil, err
	}
	s.nodeTmpl, err = template.New("").Funcs(funcs).ParseFS(content, "templates/layout.tmpl", "templates/node.tmpl")
	if err != nil {
		return nil, err
	}
	s.svcDetailTmpl, err = template.New("").Funcs(funcs).ParseFS(content,
		"templates/layout.tmpl", "templates/service.tmpl", "templates/_detail.tmpl")
	if err != nil {
		return nil, err
	}
	// layout.tmpl rides along for its shared "credits" block only; the login
	// page itself is a standalone document.
	s.loginTmpl, err = template.New("").Funcs(funcs).ParseFS(content, "templates/layout.tmpl", "templates/login.tmpl")
	if err != nil {
		return nil, err
	}
	for _, p := range []struct {
		dst  **template.Template
		file string
	}{
		{&s.homeTmpl, "templates/admin_home.tmpl"},
		{&s.settingsTmpl, "templates/admin_settings.tmpl"},
		{&s.alertsTmpl, "templates/admin_alerts.tmpl"},
		{&s.perfAdminTmpl, "templates/admin_perf.tmpl"},
		{&s.tokensTmpl, "templates/admin_tokens.tmpl"},
		{&s.alertFormTmpl, "templates/admin_alert_form.tmpl"},
		{&s.agentsTmpl, "templates/admin_agents.tmpl"},
		{&s.agentFormTmpl, "templates/admin_agent_form.tmpl"},
		{&s.servicesTmpl, "templates/admin_services.tmpl"},
		{&s.serviceEditTmpl, "templates/admin_service_edit.tmpl"},
		{&s.usersTmpl, "templates/admin_users.tmpl"},
		{&s.probesTmpl, "templates/admin_probes.tmpl"},
		{&s.probeFormTmpl, "templates/admin_probe_form.tmpl"},
		{&s.statusTmpl, "templates/status_page.tmpl"},
		{&s.pagesTmpl, "templates/admin_pages.tmpl"},
		{&s.pageEditTmpl, "templates/admin_page_edit.tmpl"},
		{&s.slaTmpl, "templates/admin_sla.tmpl"},
		{&s.embedTmpl, "templates/embed.tmpl"},
		{&s.embedsTmpl, "templates/admin_embeds.tmpl"},
		{&s.embedEditTmpl, "templates/admin_embed_edit.tmpl"},
	} {
		*p.dst, err = template.New("").Funcs(funcs).ParseFS(content, "templates/layout.tmpl", p.file)
		if err != nil {
			return nil, err
		}
	}

	// Home: the dashboard when logged in, else the default public status page,
	// else the login page.
	s.mux.HandleFunc("GET /{$}", s.public(s.home))
	s.mux.HandleFunc("GET /fragments/monitors", s.authed(s.monitorsFragment))
	s.mux.HandleFunc("GET /monitor/{name}", s.authed(s.monitorPage))
	s.mux.HandleFunc("GET /fragments/monitor/{name}", s.authed(s.monitorFragment))
	s.mux.HandleFunc("GET /node/{site}", s.authed(s.nodePage))
	s.mux.HandleFunc("GET /service/{name}", s.authed(s.servicePage))
	s.mux.HandleFunc("GET /fragments/service/{name}", s.authed(s.serviceFragment))
	s.mux.HandleFunc("POST /perf/threshold", s.authed(s.perfThreshold))
	s.mux.HandleFunc("POST /perf/reset", s.authed(s.perfResetBaseline))
	s.mux.HandleFunc("POST /maintenance/start", s.authed(s.maintenanceStart))
	s.mux.HandleFunc("POST /maintenance/extend", s.authed(s.maintenanceExtend))
	s.mux.HandleFunc("POST /maintenance/end", s.authed(s.maintenanceEnd))
	// Auth endpoints.
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("POST /login", s.loginSubmit)
	s.mux.HandleFunc("POST /logout", s.logout)
	// Admin (admin role required).
	s.mux.HandleFunc("GET /admin", s.admin(s.adminHome))
	s.mux.HandleFunc("GET /admin/users", s.admin(s.adminUsers))
	s.mux.HandleFunc("POST /admin/users/create", s.admin(s.adminUserCreate))
	s.mux.HandleFunc("POST /admin/users/password", s.admin(s.adminUserPassword))
	s.mux.HandleFunc("POST /admin/users/role", s.admin(s.adminUserRole))
	s.mux.HandleFunc("POST /admin/users/scope", s.admin(s.adminUserScope))
	s.mux.HandleFunc("POST /admin/users/delete", s.admin(s.adminUserDelete))
	s.mux.HandleFunc("GET /admin/export", s.admin(s.adminExport))
	s.mux.HandleFunc("GET /admin/sla", s.admin(s.adminSLA))
	// Public status pages + their admin management.
	s.mux.HandleFunc("GET /status/{slug}", s.public(s.statusPage))
	// Status modules: the one page other sites may frame, the ones it names.
	s.mux.HandleFunc("GET /embed/{slug}", s.embedPage)
	s.mux.HandleFunc("GET /admin/embeds", s.admin(s.adminEmbeds))
	s.mux.HandleFunc("POST /admin/embeds/create", s.admin(s.adminEmbedCreate))
	s.mux.HandleFunc("POST /admin/embeds/delete", s.admin(s.adminEmbedDelete))
	s.mux.HandleFunc("GET /admin/embeds/edit/{slug}", s.admin(s.adminEmbedEdit))
	s.mux.HandleFunc("POST /admin/embeds/save", s.admin(s.adminEmbedSave))
	s.mux.HandleFunc("GET /admin/pages", s.admin(s.adminPages))
	s.mux.HandleFunc("POST /admin/pages/create", s.admin(s.adminPageCreate))
	s.mux.HandleFunc("POST /admin/pages/delete", s.admin(s.adminPageDelete))
	s.mux.HandleFunc("POST /admin/pages/default", s.admin(s.adminPageSetDefault))
	s.mux.HandleFunc("GET /admin/pages/edit/{slug}", s.admin(s.adminPageEdit))
	s.mux.HandleFunc("POST /admin/pages/monitors/add", s.admin(s.adminPageAddMonitor))
	s.mux.HandleFunc("POST /admin/pages/monitors/remove", s.admin(s.adminPageRemoveMonitor))
	s.mux.HandleFunc("POST /admin/pages/services/add", s.admin(s.adminPageAddService))
	s.mux.HandleFunc("POST /admin/pages/services/remove", s.admin(s.adminPageRemoveService))
	if s.probes != nil {
		s.mux.HandleFunc("GET /admin/settings", s.admin(s.adminSettings))
		s.mux.HandleFunc("POST /admin/settings/save", s.admin(s.adminSettingsSave))
		s.mux.HandleFunc("GET /admin/alerts", s.admin(s.adminAlerts))
		s.mux.HandleFunc("GET /admin/alerts/new", s.admin(s.adminAlertNew))
		s.mux.HandleFunc("GET /admin/alerts/edit/{name}", s.admin(s.adminAlertEdit))
		s.mux.HandleFunc("POST /admin/alerts/save", s.admin(s.adminAlertSave))
		s.mux.HandleFunc("POST /admin/alerts/test", s.admin(s.adminAlertTest))
		s.mux.HandleFunc("POST /admin/alerts/delete", s.admin(s.adminAlertDelete))
		s.mux.HandleFunc("POST /admin/alerts/routes/save", s.admin(s.adminAlertRouteSave))
		s.mux.HandleFunc("GET /admin/tokens", s.admin(s.adminTokens))
		s.mux.HandleFunc("POST /admin/tokens/create", s.admin(s.adminTokenCreate))
		s.mux.HandleFunc("POST /admin/tokens/delete", s.admin(s.adminTokenDelete))
		s.mux.HandleFunc("GET /api/admin/probes", s.apiToken("probes", s.apiProbes))
		s.mux.HandleFunc("GET /api/admin/probes/{name}", s.apiToken("probes", s.apiProbeGet))
		s.mux.HandleFunc("PUT /api/admin/probes/{name}", s.apiToken("probes", s.apiProbePut))
		s.mux.HandleFunc("PATCH /api/admin/probes/{name}", s.apiToken("probes", s.apiProbePatch))
		s.mux.HandleFunc("GET /api/vitals/targets", s.apiToken("vitals", s.apiVitalsTargets))
		s.mux.HandleFunc("POST /api/vitals/results", s.apiToken("vitals", s.apiVitalsResult))
		s.mux.HandleFunc("GET /admin/perf", s.admin(s.adminPerf))
		s.mux.HandleFunc("POST /admin/perf/params", s.admin(s.adminPerfParams))
		s.mux.HandleFunc("POST /admin/perf/threshold/delete", s.admin(s.adminPerfThresholdDelete))
		s.mux.HandleFunc("POST /admin/perf/workers/forget", s.admin(s.adminLabWorkerForget))
		s.mux.HandleFunc("POST /admin/alerts/routes/delete", s.admin(s.adminAlertRouteDelete))
		s.mux.HandleFunc("GET /admin/agents", s.admin(s.adminAgents))
		s.mux.HandleFunc("GET /admin/agents/new", s.admin(s.adminAgentNew))
		s.mux.HandleFunc("GET /admin/agents/edit/{site}", s.admin(s.adminAgentEdit))
		s.mux.HandleFunc("POST /admin/agents/save", s.admin(s.adminAgentSave))
		s.mux.HandleFunc("POST /admin/agents/delete", s.admin(s.adminAgentDelete))
		s.mux.HandleFunc("GET /admin/services", s.admin(s.adminServices))
		s.mux.HandleFunc("POST /admin/services/create", s.admin(s.adminServiceCreate))
		s.mux.HandleFunc("POST /admin/services/delete", s.admin(s.adminServiceDelete))
		s.mux.HandleFunc("GET /admin/services/edit/{name}", s.admin(s.adminServiceEdit))
		s.mux.HandleFunc("POST /admin/services/members/add", s.admin(s.adminServiceAddMember))
		s.mux.HandleFunc("POST /admin/services/members/remove", s.admin(s.adminServiceRemoveMember))
		s.mux.HandleFunc("GET /admin/probes", s.admin(s.adminProbes))
		s.mux.HandleFunc("GET /admin/probes/new", s.admin(s.adminProbeNew))
		s.mux.HandleFunc("GET /admin/probes/edit/{name}", s.admin(s.adminProbeEdit))
		s.mux.HandleFunc("GET /admin/probes/duplicate/{name}", s.admin(s.adminProbeDuplicate))
		s.mux.HandleFunc("POST /admin/probes/apply", s.admin(s.adminProbeApply))
		s.mux.HandleFunc("POST /admin/probes/enable", s.admin(s.adminProbeEnable))
		s.mux.HandleFunc("POST /admin/probes/delete", s.admin(s.adminProbeDelete))
	}
	// Public assets & health. Only the static directory is served — the
	// embedded FS also holds the templates — and never as a listing.
	static, err := fs.Sub(content, "static")
	if err != nil {
		return nil, err
	}
	files := http.StripPrefix("/static/", http.FileServerFS(static))
	s.mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	if cfg.AgentToken != "" {
		s.mux.HandleFunc("GET /api/results", s.resultsAPI)
	}
	// A master serves the probes it has assigned to each agent; agents check in
	// here. Auth is per-agent (token → site), so it is safe to mount always.
	s.mux.HandleFunc("GET /api/assigned", s.assignedAPI)
	return s, nil
}

// Handler is the routes behind the browser-side protections: a cross-origin
// POST is refused (CSRF — a page elsewhere cannot drive an admin's session;
// API clients and agents send no Origin and pass), and no page may be framed.
// Public status pages included; the one exception is a status module, which
// lifts it for the sites it names (embedPage).
func (s *Server) Handler() http.Handler {
	h := http.NewCrossOriginProtection().Handler(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		if !s.allowFraming {
			hd.Set("X-Frame-Options", "DENY")
			hd.Set("Content-Security-Policy", "frame-ancestors 'none'")
		}
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

// --- view models ---

type Tick struct {
	Known   bool // false renders an empty placeholder
	OK      bool
	Warning bool // OK with a condition worth surfacing: rendered amber
	Title   string
}

// Bar is one bar of a card's uptime history: tickGroup consecutive slots.
type Bar struct {
	State string // up | warn | diverge | down, "empty" without a result
	Title string
}

// barRank orders the states from best to worst.
var barRank = map[string]int{"empty": 0, "up": 1, "warn": 2, "diverge": 3, "down": 4}

// groupBars folds n slots (oldest first) into bars, the worst state of each
// group winning: a single failure never hides behind a good neighbour.
func groupBars(n int, slot func(i int) Bar) []Bar {
	bars := make([]Bar, 0, (n+tickGroup-1)/tickGroup)
	for i := 0; i < n; i += tickGroup {
		bar := Bar{State: "empty"}
		for j := i; j < min(i+tickGroup, n); j++ {
			b := slot(j)
			if barRank[b.State] > barRank[bar.State] {
				bar.State = b.State
			}
			if b.Title != "" && bar.Title != "" {
				bar.Title += "\n"
			}
			bar.Title += b.Title
		}
		bars = append(bars, bar)
	}
	return bars
}

// Bars is the history the probe's card draws.
func (v MonitorView) Bars() []Bar {
	return groupBars(len(v.Ticks), func(i int) Bar {
		t := v.Ticks[i]
		b := Bar{State: "empty", Title: t.Title}
		switch {
		case !t.Known:
		case !t.OK:
			b.State = "down"
		case t.Warning:
			b.State = "warn"
		default:
			b.State = "up"
		}
		return b
	})
}

// Bars is the history the service's card draws.
func (v ServiceView) Bars() []Bar {
	return groupBars(len(v.Ticks), func(i int) Bar {
		if t := v.Ticks[i]; t.Known {
			return Bar{State: t.State}
		}
		return Bar{State: "empty"}
	})
}

// SiteBadge is one site's status on a consolidated card.
type SiteBadge struct {
	Site   string
	Status string // up | down | stale | pending
}

type MonitorView struct {
	Name      string
	Type      string
	Status    string // consolidated when multi-site, else the single site's
	Message   string // the current warning's condition, shown on the card
	Latency   string
	Uptime24h string
	Ticks     []Tick
	Maint     bool // under maintenance now
}

// MemberBadge is one probe member of a service, with its per-site status.
type MemberBadge struct {
	Site    string
	Monitor string
	Status  string // up | down | stale | pending
	Latency string // last measured latency from that site (— if none)
}

// NodeView is one node's connectivity on the master dashboard.
type NodeView struct {
	Site     string
	Local    bool
	Status   string // connected | stale | pending
	Monitors int
	LastSeen string // humanized "…​ ago" (— if never)
}

// ServiceTick is one time slot of a service's uptime bar: all members up (up),
// all down (down), or some up and some down (diverge → split green/red).
type ServiceTick struct {
	Known bool
	State string // up | down | diverge
}

// ServiceView is a consolidated logical target on the dashboard.
type ServiceView struct {
	Name    string
	Title   string
	Status  string // consolidated across members
	Auto    bool   // derived from same-named probes
	Members []MemberBadge
	Ticks   []ServiceTick
	// Uptime24h is the consolidated availability over the last day (same policy
	// as Status), "—" before the first complete hour.
	Uptime24h string
	Maint     bool // every member's probe is under maintenance now
}

type IncidentView struct {
	Site     string
	Monitor  string
	Reason   string
	Started  string
	Duration string
	Open     bool
}

type GroupView struct {
	Name     string // empty = ungrouped
	Key      string // stable id (category slug / group) remembering a collapsed row
	Up       int    // includes warnings: the service is up
	Warning  int
	Total    int
	Services []ServiceView
	Monitors []MonitorView
}

// CategoryView is a top-level dashboard tab: a set of groups sharing a probe
// `category`. Uncategorized probes fall into the default category.
type CategoryView struct {
	Name    string // raw category ("" = default)
	Label   string // display label ("Internal" for "")
	Slug    string // tab id / URL hash
	Up      int    // includes warnings: the service is up
	Warning int    // drives the amber tab chip when nothing is down
	Total   int
	Down    int // currently-down items — drives the red tab chip
	Groups  []GroupView
}

// DownRef is a currently-down card surfaced in the top-of-dashboard banner.
type DownRef struct {
	Label string
	Cat   string // originating category label (shown as a prefix when tabbed)
	Link  string
	Maint bool // down, but inside a maintenance window: expected, and nobody was alerted
}

// Summary is the dashboard's top stat row, over everything the viewer may see.
type Summary struct {
	Total, Up, Warning, Down int
	OpenIncidents            int
}

type overviewData struct {
	Scoped     bool // seen through a user's scope
	Title      string
	Nav        Nav
	Summary    Summary
	Down       []DownRef      // services/monitors down right now (top banner), across every category
	Nodes      []NodeView     // this node plus every polled agent (multi-node only)
	Categories []CategoryView // top-level tabs; a single default category renders untabbed
	Tabbed     bool           // true once any probe carries a category
	Incidents  []IncidentView
}

// SiteDetail is one site's slice of a monitor's detail page: its status, latest
// latency and uptime windows, plus its raw rows/incidents (folded into the
// page's combined chart and tables).
type SiteDetail struct {
	Site      string
	Color     string // series color on the latency chart / metrics table
	Status    string
	Latency   string // latest measured latency
	Uptime24h string
	Uptime30d string
	Uptime1y  string
	Warning   string               // the current warning's condition, if any (detail banner)
	Series    []store.LatencyPoint // bucketed latency over the selected window (chart)
	Rows      []store.ResultRow    // recent raw checks (table)
	Failures  []store.ResultRow    // failed checks over the errors span, newest first
	Incidents []IncidentView
	Perf      *PerfView // web-performance timings in the window (http probes with timings), else nil
}

// ServiceUptime is the target's availability once its nodes are consolidated —
// the figure that answers "was the service available?", as opposed to a node
// row, which answers "was it reachable from there?".
type ServiceUptime struct {
	Policy    string
	Status    string
	Uptime24h string
	Uptime30d string
	Uptime1y  string
}

// CheckRow is one recent check in the page's combined history table.
type CheckRow struct {
	Site    string
	Time    time.Time
	OK      bool
	Warning bool
	Latency time.Duration
	Message string
	Maint   bool // measured inside a maintenance window: left out of uptime
}

// chartWindow is a selectable time span for the latency chart.
type chartWindow struct {
	Key      string
	Label    string
	Dur      time.Duration
	Selected bool
}

// chartWindows are the selectable spans, in display order. 24h is the default.
var chartWindows = []chartWindow{
	{Key: "6h", Label: "6 hours", Dur: 6 * time.Hour},
	{Key: "24h", Label: "24 hours", Dur: 24 * time.Hour},
	{Key: "7d", Label: "7 days", Dur: 7 * 24 * time.Hour},
	{Key: "30d", Label: "1 month", Dur: 30 * 24 * time.Hour},
	{Key: "1y", Label: "1 year", Dur: 365 * 24 * time.Hour},
}

// parseWindow resolves the ?window= parameter to a known span (default 24h).
func parseWindow(r *http.Request) chartWindow {
	key := r.URL.Query().Get("window")
	for _, w := range chartWindows {
		if w.Key == key {
			return w
		}
	}
	return chartWindows[1] // 24h
}

type detailData struct {
	Title     string
	Nav       Nav
	Name      string
	Type      string
	URL       string // http probes: the target, shown as a link to check it by hand
	MultiSite bool
	Status    string        // consolidated when multi-site
	Chart     template.HTML // latency over time, one line per node
	Window    string        // selected chart window key
	Windows   []chartWindow // selectable spans, with Selected marked
	Sites     []SiteDetail  // per-node metrics (one compact table)
	// Warnings are the current warning conditions, one banner per distinct
	// message rather than per node: a TLS expiry is a property of the target and
	// every node reports the same text, so repeating it is noise. Nodes are named
	// only when a subset is concerned; a message shared by all of them stands alone.
	Warnings []WarningBanner
	// Service is the consolidated availability of the target as a whole, computed
	// with the same policy as the live badge. Nil on a single-node monitor.
	Service *ServiceUptime
	// Head is the stat row atop the page: the service's consolidated figures, or
	// the single node's.
	Head      HeadStats
	Incidents []IncidentView
	// Errors lists the failed checks over the errors span (the window, never
	// less than 24h, so a dent in the 24h uptime is always explained); Checks
	// the last raw checks, short windows only.
	Errors     []CheckRow
	ErrorsSpan string // "24 hours", "7 days", ...
	ErrorsMore bool   // some node had more failures than the table shows
	Checks     []CheckRow
	HasPerf    bool // some node has timings in the window: show the web-performance section
	// Drift is the probe's drift threshold (http probes with timings), tunable by
	// whoever can see the page; nil elsewhere. Back is where its forms return.
	Drift *DriftView
	Back  string
	// Vitals is the probe's Core Web Vitals section (probes with `vitals`).
	Vitals *VitalsView
	// Maint is the probe's maintenance box (hub only); nil elsewhere.
	Maint *MaintView
}

// HeadStats are the big numbers of a detail page.
type HeadStats struct {
	Latency                        string // single-node only ("" for a service)
	Uptime24h, Uptime30d, Uptime1y string
}

// WarningBanner is one distinct warning condition on a detail page and the
// nodes reporting it. Sites is empty when every node reports it.
type WarningBanner struct {
	Message string
	Sites   []string
}

// groupWarnings folds per-site warnings into one banner per distinct message,
// in first-seen order. When the messages differ between nodes (an edge serving
// an older certificate, one node losing pings) each keeps its own banner and the
// divergence itself becomes visible.
func groupWarnings(sites []SiteDetail) []WarningBanner {
	var out []WarningBanner
	idx := map[string]int{}
	for _, sd := range sites {
		if sd.Warning == "" {
			continue
		}
		i, ok := idx[sd.Warning]
		if !ok {
			i = len(out)
			idx[sd.Warning] = i
			out = append(out, WarningBanner{Message: sd.Warning})
		}
		out[i].Sites = append(out[i].Sites, sd.Site)
	}
	for i := range out {
		if len(out[i].Sites) == len(sites) {
			out[i].Sites = nil
		}
	}
	return out
}

// --- handlers ---

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	d := s.overview(requestScope(r))
	d.Nav = s.navFor(r)
	s.render(w, s.indexTmpl, "layout", d)
}

// home renders the dashboard for a logged-in user, otherwise the default public
// status page, otherwise sends the visitor to the login page.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	if currentUser(r) != nil {
		s.index(w, r)
		return
	}
	page, ok := s.homePage()
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.renderStatusPage(w, r, page)
}

// homePage picks the status page shown to anonymous visitors on "/": the
// explicit default, else the first page, else none.
func (s *Server) homePage() (store.StatusPage, bool) {
	if p, ok, err := s.st.DefaultPage(); err == nil && ok {
		return p, true
	}
	if pages, err := s.st.ListStatusPages(); err == nil && len(pages) > 0 {
		return pages[0], true
	}
	return store.StatusPage{}, false
}

func (s *Server) monitorsFragment(w http.ResponseWriter, r *http.Request) {
	s.renderFragment(w, r, s.indexTmpl, "monitors_fragment", s.overview(requestScope(r)))
}

func (s *Server) monitorPage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !requestScope(r).monitor(s.conf(), name) {
		http.NotFound(w, r)
		return
	}
	d, ok := s.detail(name, parseWindow(r))
	if !ok {
		http.NotFound(w, r)
		return
	}
	d.Nav = s.navFor(r)
	s.render(w, s.monTmpl, "layout", d)
}

func (s *Server) monitorFragment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !requestScope(r).monitor(s.conf(), name) {
		http.NotFound(w, r)
		return
	}
	d, ok := s.detail(name, parseWindow(r))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.renderFragment(w, r, s.monTmpl, "detail_fragment", d)
}

// renderFragment renders a page's timed refresh, followed by the header's
// down flag for htmx to swap out of band: a refresh that only touched the
// page body left "2 down" in the header after the probes were back.
func (s *Server) renderFragment(w http.ResponseWriter, r *http.Request, t *template.Template, name string, data any) {
	s.render(w, t, name, data)
	if err := t.ExecuteTemplate(w, "nav_down_oob", s.navFor(r)); err != nil {
		slog.Error("rendering template", "template", "nav_down_oob", "error", err)
	}
}

func (s *Server) render(w http.ResponseWriter, t *template.Template, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("rendering template", "template", name, "error", err)
	}
}

// --- data assembly ---

// overview assembles the dashboard as seen through sc (nil = everything).
func (s *Server) overview(sc *scope) overviewData {
	cfg := s.conf()
	d := overviewData{Title: cfg.SiteTitle, Scoped: sc != nil}
	if sc == nil {
		// Node probe counts span every probe: not for a restricted account.
		d.Nodes = s.nodesView()
	}

	// Two-level layout: category (tab) → group (header) → cards, both in config
	// order. slot returns indices into d.Categories and that category's Groups,
	// creating either on first use — so a group whose probes are all in services
	// still gets a header, and consolidating a probe never makes its tab vanish.
	catIdx := map[string]int{}
	type gkey struct{ cat, grp string }
	grpIdx := map[gkey]int{}
	slot := func(cat, grp string) (int, int) {
		ci, ok := catIdx[cat]
		if !ok {
			ci = len(d.Categories)
			catIdx[cat] = ci
			d.Categories = append(d.Categories, CategoryView{Name: cat, Label: categoryLabel(cat), Slug: categorySlug(cat)})
		}
		gi, ok := grpIdx[gkey{cat, grp}]
		if !ok {
			gi = len(d.Categories[ci].Groups)
			grpIdx[gkey{cat, grp}] = gi
			d.Categories[ci].Groups = append(d.Categories[ci].Groups, GroupView{Name: grp, Key: categorySlug(cat) + "/" + grp})
		}
		return ci, gi
	}
	for _, m := range cfg.Monitors {
		if sc.allows(m.Category, m.Group) {
			slot(m.Category, m.Group) // establish tab + group order
		}
	}

	// Services go under the category+group of their local member's monitor.
	localMembers := map[string]bool{}
	for _, svc := range cfg.Services {
		if !sc.serviceVisible(cfg, svc) {
			continue // its members then show on their own, where the scope allows
		}
		for _, mem := range svc.Members {
			if mem.Site == cfg.Site {
				localMembers[mem.Monitor] = true
			}
		}
		cat, grp := serviceSlot(cfg, svc)
		ci, gi := slot(cat, grp)
		sv := s.serviceView(svc)
		g := &d.Categories[ci].Groups[gi]
		g.Services = append(g.Services, sv)
		g.Total++
		d.Categories[ci].Total++
		switch sv.Status {
		case "up", "warn": // a warning IS up; the tally also counts it apart
			g.Up++
			d.Categories[ci].Up++
			if sv.Status == "warn" {
				g.Warning++
				d.Categories[ci].Warning++
			}
		case "down":
			d.Categories[ci].Down++
			d.Down = append(d.Down, DownRef{Label: sv.Title, Cat: d.Categories[ci].Label, Link: "/service/" + url.PathEscape(sv.Name), Maint: sv.Maint})
		}
	}

	// Standalone local monitors: those not represented by a service.
	for _, m := range cfg.Monitors {
		if localMembers[m.Name] || !sc.allows(m.Category, m.Group) {
			continue
		}
		ci, gi := slot(m.Category, m.Group)
		v := s.monitorView(m)
		g := &d.Categories[ci].Groups[gi]
		g.Monitors = append(g.Monitors, v)
		g.Total++
		d.Categories[ci].Total++
		switch v.Status {
		case "up", "warn":
			g.Up++
			d.Categories[ci].Up++
			if v.Status == "warn" {
				g.Warning++
				d.Categories[ci].Warning++
			}
		case "down":
			d.Categories[ci].Down++
			d.Down = append(d.Down, DownRef{Label: v.Name, Cat: d.Categories[ci].Label, Link: "/monitor/" + url.PathEscape(v.Name), Maint: v.Maint})
		}
	}

	for _, c := range d.Categories {
		d.Summary.Total += c.Total
		d.Summary.Up += c.Up
		d.Summary.Warning += c.Warning
		d.Summary.Down += c.Down
	}

	// Tabs appear only once at least one probe carries a category; otherwise the
	// single default category renders exactly as before.
	d.Tabbed = len(d.Categories) > 1 || (len(d.Categories) == 1 && d.Categories[0].Name != "")

	// A restricted account digs deeper so its own incidents still fill the list.
	limit := incidentCount
	if sc != nil {
		limit = incidentCount * 20
	}
	incs, err := s.st.Incidents(limit)
	if err != nil {
		slog.Error("loading incidents", "error", err)
	}
	for _, inc := range incs {
		if len(d.Incidents) == incidentCount {
			break
		}
		if sc.monitor(cfg, inc.Monitor) {
			d.Incidents = append(d.Incidents, incidentView(inc))
			if inc.Open() {
				d.Summary.OpenIncidents++
			}
		}
	}
	return d
}

// defaultCategoryLabel is the tab shown for probes that declare no category.
const defaultCategoryLabel = "Internal"

// categoryLabel is the tab's display text; the empty category is the default tab.
func categoryLabel(cat string) string {
	if cat == "" {
		return defaultCategoryLabel
	}
	return cat
}

// categorySlug derives a URL-hash / attribute-safe id from a category name.
func categorySlug(cat string) string {
	if cat == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range strings.ToLower(cat) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// siteInfoFor returns the siteInfo (with its stale window) for a site name, or a
// never-stale placeholder if the site is not a currently-configured one.
func (s *Server) siteInfoFor(site string) siteInfo {
	for _, si := range s.siteList() {
		if si.name == site {
			return si
		}
	}
	return siteInfo{name: site}
}

// serviceView builds a consolidated card for a service from its members' status.
func (s *Server) serviceView(svc config.Service) ServiceView {
	v := ServiceView{Name: svc.Name, Title: svc.Title, Status: "pending", Auto: svc.Auto}
	v.Maint = len(svc.Members) > 0
	for _, m := range svc.Members {
		v.Maint = v.Maint && s.underMaintenance(m.Monitor)
	}
	if v.Title == "" {
		v.Title = svc.Name
	}
	statuses := make([]string, 0, len(svc.Members))
	memberHistory := make([][]store.ResultRow, 0, len(svc.Members))
	for _, m := range svc.Members {
		st, last, has := s.siteStatus(s.siteInfoFor(m.Site), m.Monitor)
		statuses = append(statuses, st)
		lat := "—"
		if has {
			lat = fmtLatency(last.Latency)
		}
		v.Members = append(v.Members, MemberBadge{Site: m.Site, Monitor: m.Monitor, Status: st, Latency: lat})
		rows, err := s.st.RecentResults(m.Site, m.Monitor, tickCount)
		if err != nil {
			slog.Error("loading results", "site", m.Site, "monitor", m.Monitor, "error", err)
		}
		memberHistory = append(memberHistory, rows)
	}
	v.Status = s.consolidate(statuses)
	v.Ticks = serviceTicks(memberHistory)
	v.Uptime24h = "—"
	targets := make([]store.Target, 0, len(svc.Members))
	for _, m := range svc.Members {
		targets = append(targets, store.Target{Site: m.Site, Monitor: m.Monitor})
	}
	if ratios, hours, err := s.st.ConsolidatedUptimes(targets, []time.Time{time.Now().Add(-24 * time.Hour)}, s.conf().Consolidation); err != nil {
		slog.Error("consolidated uptime", "service", svc.Name, "error", err)
	} else if hours[0] > 0 {
		v.Uptime24h = fmt.Sprintf("%.2f%%", ratios[0]*100)
	}
	return v
}

// serviceTicks builds the consolidated uptime bar. Results are aligned by
// position (newest first) — members share the same interval — and each slot is
// up (all up), down (all down) or diverge (mixed). Oldest slot is left-most.
func serviceTicks(history [][]store.ResultRow) []ServiceTick {
	ticks := make([]ServiceTick, tickCount)
	for pos := 0; pos < tickCount; pos++ {
		up, down := 0, 0
		for _, rows := range history {
			if pos < len(rows) {
				if rows[pos].OK {
					up++
				} else {
					down++
				}
			}
		}
		t := ServiceTick{}
		if up+down > 0 {
			t.Known = true
			switch {
			case down == 0:
				t.State = "up"
			case up == 0:
				t.State = "down"
			default:
				t.State = "diverge"
			}
		}
		ticks[tickCount-1-pos] = t
	}
	return ticks
}

// nodesView reports connectivity of this node plus every polled agent. A node is
// "connected" when its freshest result is within its stale window, else "stale".
func (s *Server) nodesView() []NodeView {
	sites := s.siteList()
	if len(sites) < 2 {
		return nil // single node: nothing to show
	}
	names := make([]string, len(sites))
	for i, si := range sites {
		names[i] = si.name
	}
	sums, err := s.st.SiteSummaries(names)
	if err != nil {
		slog.Error("loading site summaries", "error", err)
	}
	out := make([]NodeView, 0, len(sites))
	local := s.conf().Site
	for _, si := range sites {
		nv := NodeView{Site: si.name, Local: si.name == local, Status: "pending", LastSeen: "—"}
		if sum, ok := sums[si.name]; ok {
			nv.Monitors = sum.Monitors
			if !sum.LastSeen.IsZero() {
				age := time.Since(sum.LastSeen)
				nv.LastSeen = fmtAge(age) + " ago"
				switch {
				case si.staleAfter > 0 && age > si.staleAfter:
					nv.Status = "stale"
				default:
					nv.Status = "connected"
				}
			}
		}
		out = append(out, nv)
	}
	return out
}

// fmtAge renders a short humanized duration (e.g. "12s", "3m", "2h").
func fmtAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// siteStatus returns the current status of (site, monitor) and the last result.
func (s *Server) siteStatus(si siteInfo, monitor string) (status string, last store.ResultRow, has bool) {
	last, has, err := s.st.LatestResult(si.name, monitor)
	if err != nil {
		slog.Error("loading result", "site", si.name, "monitor", monitor, "error", err)
	}
	if !has {
		return "pending", last, false
	}
	if si.staleAfter > 0 && time.Since(last.Time) > si.staleAfter {
		return "stale", last, true
	}
	if last.OK {
		if last.Warning {
			return "warn", last, true // up, with a condition worth surfacing
		}
		return "up", last, true
	}
	return "down", last, true
}

// consolidate applies the configured policy to per-site statuses. stale and
// pending sites are excluded from the tally; if none remain the result is
// pending. A warning member counts as up — it IS up — but an otherwise-up
// consolidation surfaces it as warn.
func (s *Server) consolidate(statuses []string) string {
	up, considered, warns := 0, 0, 0
	for _, st := range statuses {
		switch st {
		case "up":
			up++
			considered++
		case "warn":
			up++
			considered++
			warns++
		case "down":
			considered++
		}
	}
	if considered == 0 {
		return "pending"
	}
	if config.ConsolidatedUp(s.conf().Consolidation, up, considered) {
		if warns > 0 {
			return "warn"
		}
		return "up"
	}
	return "down"
}

// monitorView builds a standalone (single-site) card for a local monitor.
// Multi-site consolidation now lives in services, not in per-name joins.
func (s *Server) monitorView(m config.Monitor) MonitorView {
	v := MonitorView{Name: m.Name, Type: m.Type, Status: "pending", Latency: "—", Uptime24h: "—", Maint: s.underMaintenance(m.Name)}

	site := s.conf().Site
	results, err := s.st.RecentResults(site, m.Name, tickCount)
	if err != nil {
		slog.Error("loading results", "monitor", m.Name, "error", err)
	}
	if len(results) > 0 {
		last := results[0]
		switch {
		case last.OK && last.Warning:
			v.Status = "warn"
			v.Message = last.Message
		case last.OK:
			v.Status = "up"
		default:
			v.Status = "down"
		}
		v.Latency = fmtLatency(last.Latency)
	}
	if up, count, err := s.st.UptimeSince(site, m.Name, time.Now().Add(-24*time.Hour)); err == nil && count > 0 {
		v.Uptime24h = fmt.Sprintf("%.2f%%", up*100)
	}
	v.Ticks = make([]Tick, tickCount)
	for i, r := range results {
		title := r.Time.Format("2006-01-02 15:04:05") + " · " + fmtLatency(r.Latency)
		if r.Message != "" {
			title += " · " + r.Message
		}
		v.Ticks[tickCount-1-i] = Tick{Known: true, OK: r.OK, Warning: r.OK && r.Warning, Title: title}
	}
	return v
}

func (s *Server) detail(name string, win chartWindow) (detailData, bool) {
	var mon *config.Monitor
	live := s.conf().Monitors
	for i := range live {
		if live[i].Name == name {
			mon = &live[i]
			break
		}
	}
	if mon == nil {
		return detailData{}, false
	}

	// A monitor is node-local; its detail shows this node's own site. Cross-site
	// consolidation is presented through services, not the monitor detail.
	d := detailData{
		Title: mon.Name + " — " + s.conf().SiteTitle,
		Name:  mon.Name,
		Type:  mon.Type,
	}
	d.URL = mon.TargetURL()
	sd := s.siteDetail(s.siteInfoFor(s.conf().Site), name, win)
	d.Status = sd.Status
	d.Sites = []SiteDetail{sd}
	d.Drift, d.Back = s.driftView(name), "/monitor/"+url.PathEscape(name)
	d.Vitals = s.vitalsView(name, win)
	d.Maint = s.maintView(name, win)
	s.finishDetail(&d, win)
	return d, true
}

func (s *Server) siteDetail(si siteInfo, name string, win chartWindow) SiteDetail {
	sd := SiteDetail{Site: si.name, Status: "pending", Uptime24h: "—", Uptime30d: "—", Uptime1y: "—"}

	status, last, _ := s.siteStatus(si, name)
	sd.Status = status
	if status == "warn" {
		sd.Warning = last.Message
	}

	// Chart series (~150 buckets): raw for short windows (always fresh), the
	// hourly rollup for wide windows (bounded cost regardless of retention).
	since := time.Now().Add(-win.Dur)
	series, err := s.latencySeries(si.name, name, since, win.Dur)
	if err != nil {
		slog.Error("loading latency series", "site", si.name, "monitor", name, "error", err)
	}
	sd.Series = series

	// What broke over the errors span (a partial index keeps this cheap). The
	// last N raw checks are almost always successes, so they cannot explain a
	// dent in the uptime; on a wide window they only span minutes and are not
	// loaded at all — just the newest result, for the latency cell.
	if fails, err := s.st.FailedResults(si.name, name, time.Now().Add(-errorsSpan(win.Dur)), historyCount); err == nil {
		sd.Failures = fails
	} else {
		slog.Error("loading failures", "site", si.name, "monitor", name, "error", err)
	}
	sd.Latency = "—"
	if errorsWindow(win.Dur) {
		if last, has, err := s.st.LatestResult(si.name, name); err == nil && has {
			sd.Latency = fmtLatency(last.Latency)
		}
	} else {
		rows, err := s.st.RecentResults(si.name, name, historyCount)
		if err != nil {
			slog.Error("loading results", "site", si.name, "monitor", name, "error", err)
		}
		sd.Rows = rows
		if len(rows) > 0 {
			sd.Latency = fmtLatency(rows[0].Latency) // newest first
		}
	}
	// Uptime windows are fixed (independent of the chart window): 24h from raw
	// (small, fresh), 30d/1y from the rollup (cheap at any retention).
	if up, count, err := s.st.UptimeSince(si.name, name, time.Now().Add(-24*time.Hour)); err == nil && count > 0 {
		sd.Uptime24h = fmt.Sprintf("%.2f%%", up*100)
	}
	if up, count, err := s.st.UptimeFromRollup(si.name, name, time.Now().Add(-30*24*time.Hour)); err == nil && count > 0 {
		sd.Uptime30d = fmt.Sprintf("%.2f%%", up*100)
	}
	if up, count, err := s.st.UptimeFromRollup(si.name, name, time.Now().Add(-365*24*time.Hour)); err == nil && count > 0 {
		sd.Uptime1y = fmt.Sprintf("%.2f%%", up*100)
	}

	incs, err := s.st.MonitorIncidents(si.name, name, incidentCount)
	if err != nil {
		slog.Error("loading incidents", "site", si.name, "monitor", name, "error", err)
	}
	for _, inc := range incs {
		sd.Incidents = append(sd.Incidents, incidentView(inc))
	}
	sd.Perf = s.perfView(si.name, name, win)
	return sd
}

func incidentView(inc store.Incident) IncidentView {
	return IncidentView{
		Site:     inc.Site,
		Monitor:  inc.Monitor,
		Reason:   inc.Reason,
		Started:  inc.StartedAt.Format("2006-01-02 15:04"),
		Duration: inc.Duration().Round(time.Second).String(),
		Open:     inc.Open(),
	}
}

func fmtLatency(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// probeURL resolves a probe by name and returns its clickable target URL (see
// config.Monitor.TargetURL). For a caller already holding the Monitor, use
// TargetURL directly — a second lookup could hit a different config snapshot.
func (s *Server) probeURL(monitor string) string {
	for _, m := range s.conf().Monitors {
		if m.Name == monitor {
			return m.TargetURL()
		}
	}
	return ""
}

// errorsWindow reports whether a window is wide enough that the recent-checks
// table is dropped: a month or a year of history is about when things broke,
// not about the last few minutes of successful checks.
func errorsWindow(dur time.Duration) bool { return dur >= 30*24*time.Hour }

// errorsSpan is how far back the errors table looks: the chart window, but
// never less than the 24h of the uptime figure it has to explain.
func errorsSpan(win time.Duration) time.Duration { return max(win, 24*time.Hour) }

// spanLabel names a span by the chart window of that length ("24 hours").
func spanLabel(d time.Duration) string {
	for _, w := range chartWindows {
		if w.Dur == d {
			return w.Label
		}
	}
	return d.String()
}

// rawWindowMax is the widest chart window served from raw results; wider windows
// read the pre-aggregated hourly rollup so cost stays flat as data grows.
const rawWindowMax = 24 * time.Hour

// latencySeries returns the chart series for a window: raw (bucketed) for short
// windows — always fresh — and the hourly rollup for wide ones.
func (s *Server) latencySeries(site, monitor string, since time.Time, dur time.Duration) ([]store.LatencyPoint, error) {
	if dur <= rawWindowMax {
		return s.st.LatencySeries(site, monitor, since, bucketMs(dur))
	}
	return s.st.LatencySeriesRollup(site, monitor, since, bucketMs(dur))
}

// seriesPalette is the categorical color order for latency series (one per
// node). Validated colorblind-safe on the dark surface (dataviz skill); paired
// with a legend + a direct label at each line's end so identity is never color
// alone. Assigned in fixed order, never cycled.
var seriesPalette = []string{"#4a97d0", "#c1811f", "#c96ba3", "#1f9e63", "#9370d6", "#cf4f49"}

// finishDetail derives the page's combined latency chart, a single per-node
// metrics table (via Sites), and merged incident/recent-check tables from the
// per-site rows already loaded into d.Sites.
func (s *Server) finishDetail(d *detailData, win chartWindow) {
	d.Window = win.Key
	d.Windows = make([]chartWindow, len(chartWindows))
	for i, w := range chartWindows {
		w.Selected = w.Key == win.Key
		d.Windows[i] = w
	}
	// Cap both tables PER NODE, not globally: a high-cadence node (e.g. the
	// local hub) would otherwise fill the whole list and hide the agents.
	const perNodeChecks = 25
	d.ErrorsSpan = spanLabel(errorsSpan(win.Dur))
	d.Warnings = groupWarnings(d.Sites)
	add := func(dst []CheckRow, site string, rows []store.ResultRow) []CheckRow {
		for _, r := range rows[:min(len(rows), perNodeChecks)] {
			dst = append(dst, CheckRow{
				Site: site, Time: r.Time, OK: r.OK, Warning: r.Warning,
				Latency: r.Latency, Message: r.Message, Maint: d.Maint.covers(r.Time),
			})
		}
		return dst
	}
	for i := range d.Sites {
		sd := &d.Sites[i]
		d.HasPerf = d.HasPerf || sd.Perf != nil
		sd.Color = seriesPalette[i%len(seriesPalette)]
		d.Incidents = append(d.Incidents, sd.Incidents...)
		d.Errors = add(d.Errors, sd.Site, sd.Failures) // newest-first
		d.ErrorsMore = d.ErrorsMore || len(sd.Failures) > perNodeChecks
		d.Checks = add(d.Checks, sd.Site, sd.Rows)
	}
	newestFirst := func(c []CheckRow) {
		sort.Slice(c, func(a, b int) bool { return c[a].Time.After(c[b].Time) })
	}
	sort.Slice(d.Incidents, func(a, b int) bool { return d.Incidents[a].Started > d.Incidents[b].Started })
	newestFirst(d.Errors)
	newestFirst(d.Checks)
	switch {
	case d.Service != nil:
		d.Head = HeadStats{Uptime24h: d.Service.Uptime24h, Uptime30d: d.Service.Uptime30d, Uptime1y: d.Service.Uptime1y}
	case len(d.Sites) > 0:
		sd := d.Sites[0]
		d.Head = HeadStats{Latency: sd.Latency, Uptime24h: sd.Uptime24h, Uptime30d: sd.Uptime30d, Uptime1y: sd.Uptime1y}
	}
	now := time.Now()
	d.Chart = latencyChart(d.Sites, now.Add(-win.Dur), now)
}

// uptimeLevel buckets an uptime figure ("99.95%") for coloring, Grafana-style
// thresholds: good from 99.9%, degraded from 99%, bad below; none when unknown.
func uptimeLevel(s string) string {
	v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	switch {
	case err != nil:
		return "none"
	case v >= 99.9:
		return "good"
	case v >= 99:
		return "degraded"
	default:
		return "bad"
	}
}

// bucketMs picks a time-bucket width so a window renders in ~150 points.
func bucketMs(dur time.Duration) int64 {
	ms := dur.Milliseconds() / 150
	if ms < 1000 {
		ms = 1000 // never finer than 1s
	}
	return ms
}

// latencyChart is the latency of each node over [start, end] (the selected
// window), one line per node, from the store's bucketed averages.
func latencyChart(sites []SiteDetail, start, end time.Time) template.HTML {
	c := chartSpec{ID: "latency", Label: "latency per node over time", Kind: "line", Unit: "ms",
		Start: start.UnixMilli(), End: end.UnixMilli(), Height: 180, Legend: "calcs"}
	n := 0
	for _, sd := range sites {
		cs := chartSeries{Name: sd.Site, Color: sd.Color, Points: make([][2]float64, 0, len(sd.Series))}
		for _, p := range sd.Series {
			cs.Points = append(cs.Points, [2]float64{unixMs(p.T), p.MS})
		}
		n += len(cs.Points)
		c.Series = append(c.Series, cs)
		for _, f := range sd.Failures {
			if f.Time.Before(start) {
				continue
			}
			label := "failed: " + f.Message
			if len(sites) > 1 {
				label = sd.Site + " " + label
			}
			c.Events = append(c.Events, chartEvent{T: f.Time.UnixMilli(), Color: "#ff6a5c", Label: label})
		}
	}
	if end.Sub(start) <= 0 || n+len(c.Events) < 2 {
		return "" // not enough data to plot
	}
	return c.html()
}

// htmlEsc escapes a value for interpolation into inline SVG text.
func htmlEsc(s string) string { return template.HTMLEscapeString(s) }
