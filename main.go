// eyoRadar is a KISS monitoring service: one binary, one YAML config file,
// one SQLite file.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/api"
	"eyoradar/internal/auth"
	"eyoradar/internal/check"
	"eyoradar/internal/config"
	"eyoradar/internal/export"
	"eyoradar/internal/hub"
	"eyoradar/internal/perf"
	"eyoradar/internal/store"
	"eyoradar/internal/web"

	"golang.org/x/term"
)

// version is injected at build time via -ldflags "-X main.version=..."
var version = "dev"

// displayVersion is what the UI and -version show: the release, or — for a
// build between releases ("Unreleased", "dev") — that plus the commit Go
// embeds when building from a git checkout, so what runs is never a guess.
func displayVersion() string {
	if version != "Unreleased" && version != "dev" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}
	var rev string
	dirty := false
	for _, kv := range info.Settings {
		switch kv.Key {
		case "vcs.revision":
			rev = kv.Value
		case "vcs.modified":
			dirty = kv.Value == "true"
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if rev == "" {
		return version
	}
	if dirty {
		rev += "-dirty"
	}
	return version + " (" + rev + ")"
}

func main() {
	configPath := flag.String("config", "eyoradar.yaml", "path to YAML configuration")
	showVersion := flag.Bool("version", false, "print version and exit")
	checkOnly := flag.Bool("check", false, "validate the configuration (including checkers and alert URLs) and exit")
	addUserName := flag.String("adduser", "", "create/update an admin user with this username (prompts for a password) and exit")
	exportScope := flag.String("export", "", "write a configuration snapshot to stdout and exit: full | probes")
	backupPath := flag.String("backup", "", "write a consistent, compacted copy of the database (data included) to this path and exit; safe while the node runs")
	kumaPath := flag.String("import-kuma", "", "import the monitors and history of this Uptime Kuma database (kuma.db, 1.x or 2.x, opened read-only) and exit; shows what it would do unless -apply is given")
	apply := flag.Bool("apply", false, "with -import-kuma: write the import instead of only showing it")
	flag.Parse()
	if *showVersion {
		fmt.Println("eyoradar", displayVersion())
		return
	}
	if *addUserName != "" {
		if err := addUser(*configPath, *addUserName); err != nil {
			fmt.Fprintln(os.Stderr, "eyoradar:", err)
			os.Exit(1)
		}
		return
	}
	if *exportScope != "" {
		if err := exportConfig(*configPath, *exportScope, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "eyoradar:", err)
			os.Exit(1)
		}
		return
	}
	if *backupPath != "" {
		if err := backupDatabase(*configPath, *backupPath); err != nil {
			fmt.Fprintln(os.Stderr, "eyoradar:", err)
			os.Exit(1)
		}
		fmt.Println("backup written to", *backupPath)
		return
	}
	if *kumaPath != "" {
		if err := importKuma(*configPath, *kumaPath, *apply, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "eyoradar:", err)
			os.Exit(1)
		}
		return
	}
	if *checkOnly {
		cfg, err := config.Load(*configPath)
		if err == nil {
			err = validateConfig(cfg)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "eyoradar:", err)
			os.Exit(1)
		}
		fmt.Printf("config OK: %d monitors, %d alert channels\n", len(cfg.Monitors), len(cfg.Alerts))
		return
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	slog.Info("starting eyoradar", "version", displayVersion())

	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "eyoradar:", err)
		os.Exit(1)
	}
}

// exportConfig writes a snapshot of the node's managed configuration. Like
// addUser it only needs the database path, so it works even when runtime
// secrets (e.g. ${SIGNAL_TOKEN}) are not in the environment.
func exportConfig(configPath, scopeName string, out io.Writer) error {
	scope, err := export.ParseScope(scopeName)
	if err != nil {
		return err
	}
	dbPath, err := config.DatabasePath(configPath)
	if err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	doc, err := export.Snapshot(st, scope)
	if err != nil {
		return err
	}
	_, err = out.Write(doc)
	return err
}

// backupDatabase writes a consistent, compacted copy of the database — data
// included, unlike -export which snapshots configuration only. VACUUM INTO is
// safe while another process (the running node) holds the database, so this is
// the cron-friendly backup: copying the .db file live would silently miss the
// WAL. Like -export it needs only the database path.
func backupDatabase(configPath, dest string) error {
	dbPath, err := config.DatabasePath(configPath)
	if err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Backup(dest)
}

// addUser bootstraps or resets an admin account from the terminal, reading the
// password without echo. Creating the first user turns on authentication.
func addUser(configPath, username string) error {
	// Only the database path is needed; don't require runtime secrets (e.g.
	// ${SIGNAL_TOKEN}) just to bootstrap an admin.
	dbPath, err := config.DatabasePath(configPath)
	if err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	fmt.Fprint(os.Stderr, "Password: ")
	pw1, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, "Confirm password: ")
	pw2, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	if string(pw1) != string(pw2) {
		return fmt.Errorf("passwords do not match")
	}
	if len(pw1) < 8 {
		return fmt.Errorf("password must be at least 8 characters")
	}
	hash, err := auth.HashPassword(string(pw1))
	if err != nil {
		return err
	}
	if err := st.UpsertUser(username, hash, "admin", time.Now()); err != nil {
		return err
	}
	fmt.Printf("admin user %q created/updated\n", username)
	return nil
}

// validateConfig checks (without side effects) that every YAML monitor builds
// and every alert channel is well-formed. Used by -check.
func validateConfig(cfg *config.Config) error {
	for _, m := range cfg.Monitors {
		if _, err := check.New(m); err != nil {
			return err
		}
	}
	_, err := alert.BuildNotifiers(cfg.Alerts)
	return err
}

func run(configPath string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)

	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	inst, err := start(cfg)
	if err != nil {
		return err
	}

	for {
		select {
		case <-ctx.Done():
			slog.Info("shutting down")
			inst.stop()
			return nil
		case <-hup:
			// Validate everything we can before touching the running
			// instance: a broken config must not take the service down.
			newCfg, err := config.Load(configPath)
			if err != nil {
				slog.Error("reload failed, keeping current config", "error", err)
				continue
			}
			if err := validateConfig(newCfg); err != nil {
				slog.Error("reload failed, keeping current config", "error", err)
				continue
			}
			inst.stop() // releases the listen port and the SQLite file
			if inst, err = start(newCfg); err != nil {
				return fmt.Errorf("restarting after reload: %w", err)
			}
			slog.Info("configuration reloaded")
		}
	}
}

// registry is the runtime source of truth. It rebuilds the effective config
// from the node identity (file) plus the managed config (database), keeps the
// alert engine and the check supervisor in sync, and exposes the current
// snapshot to the web layer. reload runs at startup and after every admin
// mutation.
type registry struct {
	node    *config.Config // node identity + first-run seed values (from file)
	st      *store.Store
	engine  *alert.Engine
	super   *check.Supervisor
	pollers *hub.Manager
	ctx     context.Context

	cur     atomic.Pointer[config.Config] // effective config snapshot
	writeMu sync.Mutex                    // serializes admin mutations

	// shadowed lists the pushed probes a local probe of the same name keeps
	// out, already logged: a check-in every 30s would repeat it otherwise.
	// Guarded by writeMu.
	shadowed map[string]bool
}

// conf returns the current effective config snapshot (race-free for readers).
func (r *registry) conf() *config.Config { return r.cur.Load() }

// buildEffective assembles the effective config: node identity from the file,
// everything else from the database (settings + probes; alerts and agents move
// to the database in later steps and come from the file until then).
func (r *registry) buildEffective() (*config.Config, error) {
	eff := &config.Config{
		Listen: r.node.Listen, Database: r.node.Database, Retention: r.node.Retention,
		Site: r.node.Site, Role: r.node.Role, AgentToken: r.node.AgentToken,
		PublicURL: r.node.PublicURL, HeartbeatURL: r.node.HeartbeatURL, SecureCookies: r.node.SecureCookies, HubURL: r.node.HubURL,
	}
	agentRows, err := r.st.ListAgents()
	if err != nil {
		return nil, err
	}
	for _, a := range agentRows {
		pi, _ := config.ParseDuration(a.PollInterval)
		sa, _ := config.ParseDuration(a.StaleAfter)
		eff.Agents = append(eff.Agents, config.Agent{
			Site: a.Site, URL: a.URL, Token: a.Token, PollInterval: pi, StaleAfter: sa,
		})
	}
	alertRows, err := r.st.ListAlerts()
	if err != nil {
		return nil, err
	}
	eff.Alerts = make(map[string]config.Alert, len(alertRows))
	for _, a := range alertRows {
		eff.Alerts[a.Name] = config.Alert{
			Type: a.Type, URL: a.URL, User: a.Username, Pass: a.Password,
			Number: a.Number, Recipients: a.Recipients, FallbackURLs: a.FallbackURLs,
		}.Expanded()
	}
	routeRows, err := r.st.ListAlertRoutes()
	if err != nil {
		return nil, err
	}
	for _, rt := range routeRows {
		eff.AlertRoutes = append(eff.AlertRoutes, config.AlertRoute{Match: rt.Selector, Alerts: rt.Alerts, Replace: rt.Replace})
	}
	set, ok, err := r.st.GetSettings()
	if err != nil {
		return nil, err
	}
	if ok {
		di, _ := config.ParseDuration(set.DefaultInterval)
		dt, _ := config.ParseDuration(set.DefaultTimeout)
		dr, _ := config.ParseDuration(set.DefaultRealert)
		eff.SiteTitle = set.SiteTitle
		eff.Description = set.Description
		eff.Consolidation = set.Consolidation
		eff.AutoServiceByName = set.AutoServiceByName
		eff.Defaults = config.Defaults{
			Interval: di, Timeout: dt, FailureThreshold: set.DefaultFailureThreshold,
			Retries: set.DefaultRetries, Realert: dr, Alerts: set.DefaultAlerts,
		}
	} else { // no settings row yet: fall back to the file values
		eff.SiteTitle, eff.Consolidation, eff.Defaults = r.node.SiteTitle, r.node.Consolidation, r.node.Defaults
	}

	rows, err := r.st.ListMonitors()
	if err != nil {
		return nil, err
	}
	ms := make([]config.Monitor, 0, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		m, err := config.ParseMonitor([]byte(row.YAML))
		if err != nil {
			return nil, fmt.Errorf("monitor %q: %w", row.Name, err)
		}
		ms = append(ms, m)
	}
	svcRows, err := r.st.ListServices()
	if err != nil {
		return nil, err
	}
	for _, sv := range svcRows {
		members, err := r.st.ServiceMembers(sv.ID)
		if err != nil {
			return nil, err
		}
		svc := config.Service{Name: sv.Name, Title: sv.Title}
		for _, m := range members {
			svc.Members = append(svc.Members, config.ServiceMember{Site: m.Site, Monitor: m.Monitor})
		}
		eff.Services = append(eff.Services, svc)
	}

	if eff.AutoServiceByName {
		targets, err := r.st.ResultTargets()
		if err != nil {
			return nil, err
		}
		known := map[string]int{eff.Site: 0} // node order: this node first, then its agents
		for i, a := range eff.Agents {
			known[a.Site] = i + 1
		}
		eff.Services = append(eff.Services, deriveAutoServices(eff.Services, targets, known)...)
	}

	if err := eff.SetMonitors(ms); err != nil { // applies defaults, validates
		return nil, err
	}
	return eff, nil
}

// deriveAutoServices builds a service for each probe name observed at 2+ of the
// currently-configured sites (known), skipping names already covered by an
// explicit service. Results from retired/unknown site labels are ignored so a
// renamed node doesn't show up as a duplicate member. Members follow the node
// order (known's values: this node first), as everywhere else on the pages.
// Pure for testability.
func deriveAutoServices(explicit []config.Service, targets []store.Target, known map[string]int) []config.Service {
	covered := map[string]bool{}
	for _, sv := range explicit {
		covered[sv.Name] = true
	}
	bySite := map[string]map[string]bool{} // monitor -> set of known sites
	for _, t := range targets {
		if _, ok := known[t.Site]; !ok {
			continue
		}
		if bySite[t.Monitor] == nil {
			bySite[t.Monitor] = map[string]bool{}
		}
		bySite[t.Monitor][t.Site] = true
	}
	var out []config.Service
	for _, t := range targets { // stable order: first appearance in sorted targets
		name := t.Monitor
		if covered[name] || len(bySite[name]) < 2 {
			continue
		}
		covered[name] = true // emit once
		sites := make([]string, 0, len(bySite[name]))
		for s := range bySite[name] {
			sites = append(sites, s)
		}
		sort.Slice(sites, func(i, j int) bool { return known[sites[i]] < known[sites[j]] })
		svc := config.Service{Name: name, Title: name, Auto: true}
		for _, s := range sites {
			svc.Members = append(svc.Members, config.ServiceMember{Site: s, Monitor: name})
		}
		out = append(out, svc)
	}
	return out
}

// apply swaps in a new effective config and reconciles every dynamic part.
func (r *registry) apply(eff *config.Config) error {
	notifiers, err := alert.BuildNotifiers(eff.Alerts)
	if err != nil {
		return err
	}
	if r.node.Role == "agent" {
		notifiers = map[string]alert.Notifier{} // an agent is a pure sensor
	}
	r.cur.Store(eff)
	r.engine.SetConfig(eff)
	r.engine.SetNotifiers(notifiers)
	r.super.Reconcile(r.ctx, eff.Monitors)
	r.pollers.Reconcile(r.ctx, eff.Agents)
	return nil
}

// reload rebuilds the effective config from the database and applies it. A
// parse/validation error leaves the running config untouched.
func (r *registry) reload() error {
	eff, err := r.buildEffective()
	if err != nil {
		return err
	}
	return r.apply(eff)
}

// List returns the current live monitor set (safe for concurrent readers).
func (r *registry) List() []config.Monitor { return r.conf().Monitors }

// Reload rebuilds the effective config from the database and reconciles. Called
// by the admin UI after mutating managed config (settings, alerts, agents, …).
func (r *registry) Reload() error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.reload()
}

// Raw returns a probe's stored YAML and enabled flag (for the edit form).
func (r *registry) Raw(name string) (string, bool, bool) {
	m, err := r.st.GetMonitor(name)
	if err != nil {
		return "", false, false
	}
	return m.YAML, m.Enabled, true
}

// Apply validates a probe's YAML against the current set, persists it (verbatim,
// preserving the author's formatting) and reconciles the running checkers.
func (r *registry) Apply(yamlText, renameFrom string) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	m, err := config.ParseMonitor([]byte(yamlText))
	if err != nil {
		return err
	}
	if m.Name == "" || m.Type == "" {
		return fmt.Errorf("a probe needs at least a name and a type")
	}
	renaming := renameFrom != "" && renameFrom != m.Name
	// Validate the resulting set (uniqueness, per-type rules, alert refs). When
	// renaming, the old entry disappears from the set rather than surviving
	// alongside the new one.
	next := []config.Monitor{m}
	for _, e := range r.List() {
		if e.Name != m.Name && !(renaming && e.Name == renameFrom) {
			next = append(next, e)
		}
	}
	tmp := *r.conf()
	if err := tmp.SetMonitors(next); err != nil {
		return err
	}
	// The rename (which moves history/services/pages/deployments onto the new
	// name) and the definition upsert commit as ONE transaction: split, a
	// failure between the two would leave the row named `new` while its
	// yaml_text still says `old`, and the next reload would resurrect `old`.
	if err := r.st.ApplyMonitor(renameFrom, m.Name, m.Type, m.Group, yamlText); err != nil {
		return err
	}
	// An explicit `enabled:` in the YAML drives the database flag (which is what
	// the running set and the /admin/probes toggle read).
	if m.Enabled != nil {
		if err := r.st.SetMonitorEnabled(m.Name, *m.Enabled); err != nil {
			return err
		}
		if !*m.Enabled {
			r.resolveOpenIncident(m.Name)
		}
	}
	return r.reload()
}

func (r *registry) SetEnabled(name string, on bool) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := r.st.SetMonitorEnabled(name, on); err != nil {
		return err
	}
	if !on {
		r.resolveOpenIncident(name)
	}
	return r.reload()
}

// resolveOpenIncident closes a local monitor's open incident when it is turned
// off. A disabled monitor is no longer checked, so no "ok" result would ever
// arrive to resolve it — the incident would otherwise stay ONGOING forever.
func (r *registry) resolveOpenIncident(name string) {
	if err := r.st.ResolveIncident(r.conf().Site, name, time.Now()); err != nil {
		slog.Error("resolving incident on disable", "monitor", name, "error", err)
	}
}

func (r *registry) Delete(name string) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	// One transaction: drop the definition, its local data (results/incidents so
	// no open incident dangles) and its deployment assignments — no partial state.
	if err := r.st.DeleteMonitorFully(r.conf().Site, name); err != nil {
		return err
	}
	return r.reload()
}

// ReconcileManaged makes this agent's master-pushed probe set exactly match what
// the master assigned (from a check-in). Managed probes (source='hub') are
// upserted and stale ones removed; a locally-defined probe of the same name is
// never touched, and non-deployable types are refused (defence in depth). It
// reloads the running set only when something actually changed.
func (r *registry) ReconcileManaged(probes []api.ProbeDef) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()

	rows, err := r.st.ListMonitors()
	if err != nil {
		return err
	}
	bySrc := make(map[string]store.MonitorRow, len(rows))
	for _, m := range rows {
		bySrc[m.Name] = m
	}

	site := r.conf().Site
	desired := make(map[string]bool, len(probes))
	shadowed := map[string]bool{}
	changed := false
	for _, p := range probes {
		if !config.IsDeployable(p.Type) {
			slog.Warn("agent refused a non-deployable pushed probe", "monitor", p.Name, "type", p.Type)
			continue
		}
		// What runs is the YAML, not the envelope: its own type and name must be
		// the ones just checked, or a hub (or anyone between) could push a
		// postgres probe labelled http, or one named after a local probe.
		// Refused, a probe already here is kept as it is: a YAML this agent
		// cannot parse may only come from a newer hub, and dropping the probe
		// would delete its history.
		if m, err := config.ParseMonitor([]byte(p.YAML)); err != nil || m.Type != p.Type || m.Name != p.Name {
			slog.Warn("agent refused a pushed probe whose YAML it cannot run as announced", "monitor", p.Name, "type", p.Type, "error", err)
			desired[p.Name] = true
			continue
		}
		if existing, ok := bySrc[p.Name]; ok && existing.Source != "hub" {
			if !r.shadowed[p.Name] {
				slog.Warn("skipping master-assigned probe: a local probe of the same name exists (logged once)", "monitor", p.Name)
			}
			shadowed[p.Name] = true
			continue
		}
		desired[p.Name] = true
		if existing, ok := bySrc[p.Name]; !ok || existing.YAML != p.YAML {
			if err := r.st.UpsertManagedMonitor(p.Name, p.Type, p.Group, p.YAML); err != nil {
				return err
			}
			changed = true
		}
	}
	r.shadowed = shadowed // a name no longer shadowed is logged again if it comes back
	for name, m := range bySrc {
		if m.Source != "hub" || desired[name] {
			continue
		}
		if err := r.st.DeleteMonitor(name); err != nil {
			return err
		}
		if err := r.st.DeleteMonitorData(site, name); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return r.reload()
}

// seedMonitors imports the YAML monitors into the database on first run only
// (empty table). Thereafter the database is authoritative and probes are
// managed from the admin UI; SIGHUP no longer re-imports them.
func seedMonitors(st *store.Store, cfg *config.Config) error {
	n, err := st.CountMonitors()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for _, m := range cfg.Monitors {
		on := m.IsEnabled()
		m.Enabled = nil // enabled is a database column, not part of yaml_text
		y, err := config.MarshalMonitor(m)
		if err != nil {
			return err
		}
		if err := st.UpsertMonitor(m.Name, m.Type, m.Group, string(y)); err != nil {
			return err
		}
		if !on {
			if err := st.SetMonitorEnabled(m.Name, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedSettings writes the managed global settings into the database on first
// run only (no row yet), from the YAML file values. The database is
// authoritative afterwards; edit these in /admin/settings.
func seedSettings(st *store.Store, cfg *config.Config) error {
	if _, ok, err := st.GetSettings(); err != nil || ok {
		return err
	}
	// A snapshot carries explicit retentions; a hand-written file usually only
	// has the node's single `retention`, which then applies to both.
	results, incidents := cfg.ResultsRetention, cfg.IncidentsRetention
	if results == 0 {
		results = cfg.Retention
	}
	if incidents == 0 {
		incidents = cfg.Retention
	}
	return st.SaveSettings(store.Settings{
		SiteTitle:               cfg.SiteTitle,
		Description:             cfg.Description,
		Consolidation:           cfg.Consolidation,
		DefaultInterval:         cfg.Defaults.Interval.D().String(),
		DefaultTimeout:          cfg.Defaults.Timeout.D().String(),
		DefaultFailureThreshold: cfg.Defaults.FailureThreshold,
		DefaultRetries:          cfg.Defaults.Retries,
		DefaultRealert:          cfg.Defaults.Realert.D().String(),
		DefaultAlerts:           cfg.Defaults.Alerts,
		AutoServiceByName:       cfg.AutoServiceByName,
		ResultsRetention:        results.D().String(),
		IncidentsRetention:      incidents.D().String(),
		SuccessRetention:        cfg.SuccessRetention.D().String(), // applyDefaults guarantees non-zero
	})
}

// seedServices imports the YAML-defined services into the database on first run
// only (empty table). Managed from /admin/services afterwards.
func seedServices(st *store.Store, cfg *config.Config) error {
	existing, err := st.ListServices()
	if err != nil || len(existing) > 0 {
		return err
	}
	for _, sv := range cfg.Services {
		if sv.Auto { // derived at runtime, never persisted
			continue
		}
		if err := st.CreateService(sv.Name, sv.Title); err != nil {
			return err
		}
		row, err := st.GetService(sv.Name)
		if err != nil {
			return err
		}
		for _, m := range sv.Members {
			if err := st.AddServiceMember(row.ID, m.Site, m.Monitor); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedStatusPages imports the YAML-defined public status pages on first run only.
func seedStatusPages(st *store.Store, cfg *config.Config) error {
	existing, err := st.ListStatusPages()
	if err != nil || len(existing) > 0 {
		return err
	}
	for _, p := range cfg.StatusPages {
		if err := st.CreateStatusPage(p.Slug, p.Title); err != nil {
			return err
		}
		row, err := st.GetStatusPage(p.Slug)
		if err != nil {
			return err
		}
		for _, name := range p.Services {
			if err := st.AddPageService(row.ID, name); err != nil {
				return err
			}
		}
		for _, name := range p.Monitors {
			if err := st.AddPageMonitor(row.ID, name); err != nil {
				return err
			}
		}
		if p.Default {
			if err := st.SetDefaultPage(p.Slug); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanupOrphans purges local-site results and incidents for probes that no
// longer exist in the monitors table (e.g. deleted before this fix, or removed
// while the service was down). Scoped to the local site — agents own their data.
func cleanupOrphans(st *store.Store, site string) {
	rows, err := st.ListMonitors()
	if err != nil {
		slog.Error("orphan cleanup: listing monitors", "error", err)
		return
	}
	known := make(map[string]bool, len(rows))
	for _, m := range rows {
		known[m.Name] = true
	}
	observed, err := st.SiteMonitors(site)
	if err != nil {
		slog.Error("orphan cleanup: listing site monitors", "error", err)
		return
	}
	for _, name := range observed {
		if known[name] {
			continue
		}
		if err := st.DeleteMonitorData(site, name); err != nil {
			slog.Error("orphan cleanup", "monitor", name, "error", err)
			continue
		}
		slog.Info("cleaned up orphan probe data", "site", site, "monitor", name)
	}
}

// reapAbsentAgentMonitors drops the hub's data for monitors that an agent no
// longer reports (disabled or deleted on the agent). Called after every
// successful poll with the payload's monitor set. It only reaps a monitor whose
// newest local sample is older than a grace window (the agent's stale_after, or
// a few poll intervals) so a transient absence — an agent restart before its
// probes have a fresh sample — never wipes still-live data.
func reapAbsentAgentMonitors(st *store.Store, reg *registry, site string, present map[string]struct{}) {
	observed, err := st.SiteMonitors(site)
	if err != nil {
		slog.Error("agent reap: listing site monitors", "site", site, "error", err)
		return
	}
	grace := 2 * time.Minute
	for _, a := range reg.conf().Agents {
		if a.Site != site {
			continue
		}
		if sa := a.StaleAfter.D(); sa > grace {
			grace = sa
		}
		if pi := 3 * a.PollInterval.D(); pi > grace {
			grace = pi
		}
		break
	}
	now := time.Now()
	for _, name := range observed {
		if _, ok := present[name]; ok {
			continue // still reported by the agent
		}
		last, ok, err := st.LatestResult(site, name)
		if err != nil || !ok {
			continue
		}
		if now.Sub(last.Time) < grace {
			continue // absent only briefly — keep it, the agent may be restarting
		}
		if err := st.DeleteMonitorData(site, name); err != nil {
			slog.Error("agent reap", "site", site, "monitor", name, "error", err)
			continue
		}
		slog.Info("reaped monitor no longer reported by agent", "site", site, "monitor", name)
	}
}

// seedAgents imports the YAML-defined peer nodes into the database on first run
// only. Managed from /admin/agents afterwards.
func seedAgents(st *store.Store, cfg *config.Config) error {
	if n, err := st.CountAgents(); err != nil || n > 0 {
		return err
	}
	for _, a := range cfg.Agents {
		if err := st.UpsertAgent(store.AgentRow{
			Site: a.Site, URL: a.URL, Token: a.Token,
			PollInterval: durString(a.PollInterval), StaleAfter: durString(a.StaleAfter),
		}); err != nil {
			return err
		}
	}
	return nil
}

// durString renders a Duration as a unit string, or "" when zero (so defaults
// stay unset in the database).
func durString(d config.Duration) string {
	if d == 0 {
		return ""
	}
	return d.D().String()
}

// seedAlerts imports the YAML-defined notifiers into the database on first run
// only. Managed from /admin/alerts afterwards.
func seedAlerts(st *store.Store, cfg *config.Config) error {
	if n, err := st.CountAlerts(); err != nil || n > 0 {
		return err
	}
	for name, a := range cfg.Alerts {
		if err := st.UpsertAlert(store.AlertRow{
			Name: name, Type: a.Type, URL: a.URL, Username: a.User, Password: a.Pass,
			Number: a.Number, Recipients: a.Recipients, FallbackURLs: a.FallbackURLs,
		}); err != nil {
			return err
		}
	}
	return nil
}

// seedAlertRoutes imports the YAML-defined alert routes into the database on
// first run only (an empty table). Managed from /admin/alerts afterwards.
func seedAlertRoutes(st *store.Store, cfg *config.Config) error {
	if n, err := st.CountAlertRoutes(); err != nil || n > 0 {
		return err
	}
	for _, r := range cfg.AlertRoutes {
		if err := st.UpsertAlertRoute(store.AlertRouteRow{Selector: r.Match, Alerts: r.Alerts, Replace: r.Replace}); err != nil {
			return err
		}
	}
	return nil
}

// instance is one running incarnation of the service; SIGHUP stops it and
// starts a fresh one.
type instance struct {
	cancel   context.CancelFunc
	super    *check.Supervisor
	pollers  *hub.Manager
	consumer sync.WaitGroup
	results  chan check.Result
	httpSrv  *http.Server
	st       *store.Store
}

func start(cfg *config.Config) (*instance, error) {
	st, err := store.Open(cfg.Database)
	if err != nil {
		return nil, err
	}
	// First-run seed of the managed config into the database.
	if err := seedMonitors(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedSettings(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedAlerts(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedAlertRoutes(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedServices(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedStatusPages(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := seedAgents(st, cfg); err != nil {
		st.Close()
		return nil, err
	}
	cleanupOrphans(st, cfg.Site)

	reg := &registry{node: cfg, st: st}
	eff, err := reg.buildEffective()
	if err != nil {
		st.Close()
		return nil, err
	}
	warnUnscopedUsers(st)

	// An agent is a pure sensor: the hub owns alerting, so an agent wires no
	// notifiers (incidents are still recorded locally for its own page).
	notifiers, err := alert.BuildNotifiers(eff.Alerts)
	if err != nil {
		st.Close()
		return nil, err
	}
	if cfg.Role == "agent" {
		notifiers = map[string]alert.Notifier{}
	}
	engine, err := alert.NewEngine(eff, st, notifiers)
	if err != nil {
		st.Close()
		return nil, err
	}
	// Windows loaded before the first result is judged.
	var maint *maintenanceKeeper
	if cfg.Role != "agent" {
		maint = &maintenanceKeeper{st: st, engine: engine}
		maint.sync(time.Now())
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		st.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	inst := &instance{cancel: cancel, st: st}

	// Pipeline: supervisor-managed checkers + hub pollers -> results channel ->
	// single consumer (one SQLite writer, lock-free alert state machine).
	inst.results = make(chan check.Result, 64)
	inst.super = check.NewSupervisor(cfg.Site, inst.results)
	inst.pollers = hub.NewManager(inst.results)

	reg.engine, reg.super, reg.pollers, reg.ctx = engine, inst.super, inst.pollers, ctx
	reg.cur.Store(eff) // publish before the web layer reads conf()

	// When an agent stops reporting a monitor (disabled or deleted there), reap
	// the hub's stale copy so it doesn't linger down forever with a dangling
	// incident. Gated on staleness so a transient agent restart never wipes data.
	inst.pollers.SetReaper(func(site string, present map[string]struct{}) {
		reapAbsentAgentMonitors(st, reg, site, present)
	})

	srv, err := web.New(reg.conf, st, reg)
	if err != nil {
		inst.super.StopAll()
		cancel()
		st.Close()
		return nil, err
	}
	srv.SetVersion(displayVersion())
	if maint != nil {
		srv.SetMaintenance(engine.NotifyMaintenance, func() { maint.sync(time.Now()) }, engine.InMaintenance)
	}
	// Drift detection runs where alerting does: on the hub only.
	var tracker *perf.Tracker
	if cfg.Role != "agent" {
		tracker = perf.NewTracker(st, engine)
		srv.SetPerfReset(tracker.Reset)
		srv.SetVitalsObserver(tracker.ObserveVitals)
	}

	inst.consumer.Add(1)
	go func() {
		defer inst.consumer.Done()
		for r := range inst.results {
			if r.Timing != nil {
				// A web-performance sample: stored apart, never an availability
				// verdict, so it bypasses the results history and the up/down
				// alerting. On the hub it feeds the drift detection, which warns
				// on its own when the server time leaves its learned reference.
				if err := st.InsertTiming(r.Site, r.Monitor, timingRow(r.Time, r.Timing)); err != nil {
					slog.Error("storing timing", "site", r.Site, "monitor", r.Monitor, "error", err)
					continue
				}
				if tracker != nil {
					if m, ok := monitorNamed(reg.conf(), r.Monitor); ok {
						if err := tracker.Observe(r.Site, m); err != nil {
							slog.Error("perf drift", "site", r.Site, "monitor", r.Monitor, "error", err)
						}
					}
				}
				continue
			}
			slog.Info("check", "site", r.Site, "monitor", r.Monitor, "ok", r.OK, "latency", r.Latency, "message", r.Message)
			if err := st.InsertResultFull(r.Site, r.Monitor, r.Time, r.OK, r.Warning, r.Latency, r.Message); err != nil {
				slog.Error("storing result", "site", r.Site, "monitor", r.Monitor, "error", err)
			}
			engine.Process(r)
		}
	}()

	// Start the checkers and agent pollers for the current effective config.
	// A hub's pollers are producers on the same results channel, tagging their
	// results with each agent's site.
	if err := reg.reload(); err != nil {
		slog.Error("loading config from database", "error", err)
	}
	pingSelfTest(reg.List())

	go pruneLoop(ctx, st, cfg.Retention.D())
	go autoServiceRefresh(ctx, reg)
	go rollupLoop(ctx, st, cfg.Retention.D())
	if maint != nil {
		go maint.loop(ctx)
	}
	if cfg.HeartbeatURL != "" {
		go heartbeatLoop(ctx, cfg.HeartbeatURL)
	}
	// On an agent (has a hub URL and its own token), check in with the master to
	// pull the probes it has assigned to this site.
	if cfg.HubURL != "" && cfg.AgentToken != "" {
		go checkinLoop(ctx, reg, cfg.HubURL, cfg.AgentToken, newHubWatch(reg, cfg))
	}

	inst.httpSrv = &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,   // Slowloris: cap time to send headers
		ReadTimeout:       30 * time.Second,  // whole request (incl. admin form body)
		WriteTimeout:      30 * time.Second,  // response
		IdleTimeout:       120 * time.Second, // keep-alive idle
		MaxHeaderBytes:    1 << 16,           // 64 KiB of headers
	}
	go func() {
		slog.Info("status page listening", "addr", cfg.Listen)
		if err := inst.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			slog.Error("http server", "error", err)
		}
	}()
	return inst, nil
}

// monitorNamed finds a probe of the effective config by name.
func monitorNamed(cfg *config.Config, name string) (config.Monitor, bool) {
	for _, m := range cfg.Monitors {
		if m.Name == name {
			return m, true
		}
	}
	return config.Monitor{}, false
}

// timingRow maps a pipeline timing sample to its stored form.
func timingRow(at time.Time, t *check.Timing) store.TimingRow {
	return store.TimingRow{
		Time: at, Status: t.Status, Proto: t.Proto,
		DNS: t.DNS, Connect: t.Connect, TLS: t.TLS, Server: t.Server, Transfer: t.Transfer, Total: t.Total,
		Bytes: t.Bytes, Redirects: t.Redirects, Cache: t.Cache, Error: t.Error,
	}
}

// stop tears the instance down in order: stop the checkers and pollers, close
// the pipeline so the consumer drains and exits, stop HTTP, then close the DB.
func (i *instance) stop() {
	i.cancel()          // stops the prune loop
	i.super.StopAll()   // stops and waits every checker goroutine
	i.pollers.StopAll() // stops and waits every agent poller
	close(i.results)    // no more producers → consumer finishes
	i.consumer.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := i.httpSrv.Shutdown(ctx); err != nil {
		slog.Error("http shutdown", "error", err)
	}
	if err := i.st.Close(); err != nil {
		slog.Error("closing store", "error", err)
	}
}

// pingSelfTest warns (does not abort) if ping permissions are missing for any
// ping monitor in the live set. Probes are dynamic now, so a permission problem
// surfaces as a check failure rather than preventing startup.
func pingSelfTest(monitors []config.Monitor) {
	tested := map[bool]bool{}
	for _, m := range monitors {
		if m.Type == "ping" && !tested[m.Privileged] {
			tested[m.Privileged] = true
			if err := check.SelfTestPing(m.Privileged); err != nil {
				slog.Warn("ping self-test failed; ping monitors may not work", "privileged", m.Privileged, "error", err)
			}
		}
	}
}

// autoServiceRefresh periodically rebuilds the effective config so services
// derived from same-named probes across nodes pick up newly-reporting probes.
// It is a no-op unless auto_service_by_name is enabled; reload is diff-based and
// cheap, so a modest interval keeps the constellation view current.
func autoServiceRefresh(ctx context.Context, reg *registry) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if reg.conf().AutoServiceByName {
				if err := reg.Reload(); err != nil {
					slog.Error("auto-service refresh", "error", err)
				}
			}
		case <-ctx.Done():
			return
		}
	}
}

// warnUnscopedUsers names the plain accounts without a scope: they see
// nothing (fail closed), which an account created before that rule did not.
func warnUnscopedUsers(st *store.Store) {
	users, err := st.ListUsers()
	if err != nil {
		slog.Error("listing users", "error", err)
		return
	}
	for _, u := range users {
		if !u.IsAdmin() && strings.TrimSpace(u.Scope) == "" {
			slog.Warn("user without a scope sees nothing: set one in /admin/users", "user", u.Username)
		}
	}
}

// heartbeatLoop pings an external dead-man's-switch (e.g. healthchecks.io) every
// minute while the process is alive. If eyoRadar itself dies or hangs, the pings
// stop and that independent watcher raises the "eyoRadar is down" alert — the
// answer to "who watches the watcher", since it does not depend on eyoRadar.
func heartbeatLoop(ctx context.Context, url string) {
	client := &http.Client{Timeout: 10 * time.Second}
	ping := func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			slog.Error("heartbeat request", "error", err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			slog.Warn("heartbeat ping failed", "error", alert.WithoutURL(err)) // the URL is the check's secret
			return
		}
		resp.Body.Close()
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		ping()
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// checkinLoop runs on an agent: it checks in with its master on an interval to
// pull the probes assigned to its site and reconcile its managed set. A failed
// check-in is logged and retried, and feeds the hub watch (nil = off), which
// alerts when the hub is gone.
func checkinLoop(ctx context.Context, reg *registry, hubURL, token string, watch *hubWatch) {
	client := &http.Client{Timeout: 15 * time.Second}
	url := strings.TrimRight(hubURL, "/") + "/api/assigned"
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		set, err := fetchAssigned(ctx, client, url, token)
		if err != nil {
			slog.Warn("master check-in failed", "hub", hubURL, "error", err)
		} else if err := reg.ReconcileManaged(set.Probes); err != nil {
			slog.Error("reconciling master-assigned probes", "error", err)
		}
		if watch != nil && ctx.Err() == nil {
			watch.observe(time.Now(), hubAnswered(err), fmt.Sprint(err))
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// statusError is a check-in the hub answered with an error status.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d: %s", e.code, e.body) }

func fetchAssigned(ctx context.Context, client *http.Client, url, token string) (api.ProbeSet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return api.ProbeSet{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return api.ProbeSet{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return api.ProbeSet{}, &statusError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
	}
	var set api.ProbeSet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&set); err != nil {
		return api.ProbeSet{}, fmt.Errorf("decoding assigned probes: %w", err)
	}
	return set, nil
}

// rollupLoop keeps the hourly rollup table up to date. It backfills the full
// retention once at startup, then every 5 minutes recomputes the last few hours
// (the in-progress bucket plus any late arrivals). The rollup is what makes wide
// chart/uptime windows read a few hundred pre-aggregated rows instead of
// scanning a year of raw results.
func rollupLoop(ctx context.Context, st *store.Store, fileRetention time.Duration) {
	_, resultsRet, _ := retentions(st, fileRetention)
	since := time.Now().Add(-resultsRet) // first run: backfill the whole retention
	if last, ok, err := st.MaxRollupBucket(); err == nil && ok {
		if t := last.Add(-2 * time.Hour); t.After(since) {
			since = t // subsequent runs: only fill the gap since last shutdown
		}
	}
	if err := st.RollupHourlySince(since); err != nil {
		slog.Error("rollup backfill", "error", err)
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := st.RollupHourlySince(time.Now().Add(-3 * time.Hour)); err != nil {
				slog.Error("rollup", "error", err)
			}
		case <-ctx.Done():
			return
		}
	}
}

func pruneLoop(ctx context.Context, st *store.Store, fileRetention time.Duration) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		successRet, resultsRet, incidentsRet := retentions(st, fileRetention)
		now := time.Now()
		if err := st.Prune(now.Add(-successRet), now.Add(-resultsRet), now.Add(-incidentsRet)); err != nil {
			slog.Error("pruning", "error", err)
		}
		if err := st.PruneSessions(); err != nil { // expired logins, never removed before
			slog.Error("pruning sessions", "error", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// retentions resolves the effective success/results/incidents retention from
// the managed settings, falling back to the node's file retention when a
// setting is empty or unparseable. An empty success retention means no split
// (successes follow results) — the pre-split behaviour, which upgraded
// databases keep until the admin opts in.
func retentions(st *store.Store, fileRetention time.Duration) (success, results, incidents time.Duration) {
	results, incidents = fileRetention, fileRetention
	set, ok, err := st.GetSettings()
	if err != nil || !ok {
		return results, results, incidents
	}
	if d, err := config.ParseDuration(set.ResultsRetention); err == nil && d > 0 {
		results = d.D()
	}
	if d, err := config.ParseDuration(set.IncidentsRetention); err == nil && d > 0 {
		incidents = d.D()
	}
	success = results
	if d, err := config.ParseDuration(set.SuccessRetention); err == nil && d > 0 {
		success = d.D()
	}
	return success, results, incidents
}
