// Package export snapshots a node's managed configuration — everything the
// database owns — back into the YAML shape the loader seeds from. Two uses:
// a backup you can restore into an empty database, and a starting point for a
// new node that should come up with a probe set already in place.
//
// The snapshot deliberately omits node identity (listen, database, retention,
// site, role, agent_token). Those are per-node, belong to the deployment, and
// must differ between nodes — an agent_token copied onto a second node would
// pair it with the wrong hub.
package export

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// Scope selects how much of the managed configuration is written.
type Scope string

const (
	// Full is everything the database owns: settings, alert channels, agents,
	// probes, services and status pages.
	Full Scope = "full"
	// Probes is just the probe definitions — to bootstrap another node with a
	// ready-made probe set without dragging along this node's alerting,
	// agents or status pages.
	Probes Scope = "probes"
)

// ParseScope validates a user-supplied scope name.
func ParseScope(s string) (Scope, error) {
	switch Scope(s) {
	case Full:
		return Full, nil
	case Probes:
		return Probes, nil
	}
	return "", fmt.Errorf("unknown export scope %q (use %q or %q)", s, Full, Probes)
}

// document is the exported YAML shape. Its fields and tags mirror the managed
// subset of config.Config, so the output parses straight back into it —
// TestSnapshotRoundTrips guards that. Defaults is a pointer so an empty one is
// omitted rather than written as a block of zeros.
type document struct {
	SiteTitle          string                  `yaml:"site_title,omitempty"`
	Description        string                  `yaml:"description,omitempty"`
	Consolidation      string                  `yaml:"consolidation,omitempty"`
	AutoServiceByName  bool                    `yaml:"auto_service_by_name,omitempty"`
	ResultsRetention   config.Duration         `yaml:"results_retention,omitempty"`
	IncidentsRetention config.Duration         `yaml:"incidents_retention,omitempty"`
	SuccessRetention   config.Duration         `yaml:"success_retention,omitempty"`
	Defaults           *config.Defaults        `yaml:"defaults,omitempty"`
	Alerts             map[string]config.Alert `yaml:"alerts,omitempty"`
	AlertRoutes        []config.AlertRoute     `yaml:"alert_routes,omitempty"`
	Agents             []config.Agent          `yaml:"agents,omitempty"`
	Monitors           []config.Monitor        `yaml:"monitors,omitempty"`
	Services           []config.Service        `yaml:"services,omitempty"`
	StatusPages        []config.StatusPage     `yaml:"status_pages,omitempty"`
}

// Snapshot renders the node's managed configuration as YAML.
//
// Secrets are written exactly as stored, so an alert URL kept as ${SIGNAL_TOKEN}
// stays a ${SIGNAL_TOKEN} reference rather than being expanded into the file.
// A full snapshot still carries whatever literal secrets the database holds —
// treat the output accordingly.
func Snapshot(st *store.Store, scope Scope) ([]byte, error) {
	var doc document
	if err := addMonitors(st, &doc, scope); err != nil {
		return nil, err
	}
	if scope == Full {
		if err := addSettings(st, &doc); err != nil {
			return nil, err
		}
		if err := addAlerts(st, &doc); err != nil {
			return nil, err
		}
		if err := addAlertRoutes(st, &doc); err != nil {
			return nil, err
		}
		if err := addAgents(st, &doc); err != nil {
			return nil, err
		}
		if err := addServices(st, &doc); err != nil {
			return nil, err
		}
		if err := addStatusPages(st, &doc); err != nil {
			return nil, err
		}
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("rendering snapshot: %w", err)
	}
	return append([]byte(header(scope)), out...), nil
}

func header(scope Scope) string {
	h := "# eyoRadar configuration snapshot (scope: " + string(scope) + ").\n" +
		"# Seeds an empty database on first start; node identity (listen, database,\n" +
		"# site, role, agent_token) is NOT included and must be supplied per node.\n"
	if scope == Probes {
		h += "# Alert routing is stripped: wire the target node's own alert channels.\n"
	}
	return h + "\n"
}

func addMonitors(st *store.Store, doc *document, scope Scope) error {
	rows, err := st.ListMonitors()
	if err != nil {
		return fmt.Errorf("listing probes: %w", err)
	}
	for _, row := range rows {
		m, err := config.ParseMonitor([]byte(row.YAML))
		if err != nil {
			return fmt.Errorf("probe %q: %w", row.Name, err)
		}
		// A probes-only snapshot travels to a node that has its own alerting, so
		// drop the routing: loading a probe that references an alert channel the
		// target does not define is a hard validation error.
		if scope == Probes {
			m.Alerts = nil
		}
		// enabled is a database column rather than part of the stored YAML, so
		// carry it explicitly — otherwise a disabled probe comes back enabled.
		if !row.Enabled {
			off := false
			m.Enabled = &off
		}
		doc.Monitors = append(doc.Monitors, m)
	}
	return nil
}

func addSettings(st *store.Store, doc *document) error {
	set, ok, err := st.GetSettings()
	if err != nil {
		return fmt.Errorf("reading settings: %w", err)
	}
	if !ok {
		return nil
	}
	interval, _ := config.ParseDuration(set.DefaultInterval)
	timeout, _ := config.ParseDuration(set.DefaultTimeout)
	realert, _ := config.ParseDuration(set.DefaultRealert)
	doc.SiteTitle = set.SiteTitle
	doc.Description = set.Description
	doc.Consolidation = set.Consolidation
	doc.AutoServiceByName = set.AutoServiceByName
	doc.ResultsRetention, _ = config.ParseDuration(set.ResultsRetention)
	doc.IncidentsRetention, _ = config.ParseDuration(set.IncidentsRetention)
	doc.SuccessRetention, _ = config.ParseDuration(set.SuccessRetention)
	doc.Defaults = &config.Defaults{
		Interval: interval, Timeout: timeout, FailureThreshold: set.DefaultFailureThreshold,
		Retries: set.DefaultRetries, Realert: realert, Alerts: set.DefaultAlerts,
	}
	return nil
}

func addAlerts(st *store.Store, doc *document) error {
	rows, err := st.ListAlerts()
	if err != nil {
		return fmt.Errorf("listing alert channels: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	doc.Alerts = make(map[string]config.Alert, len(rows))
	for _, a := range rows {
		doc.Alerts[a.Name] = config.Alert{
			Type: a.Type, URL: a.URL, User: a.Username, Pass: a.Password,
			Number: a.Number, Recipients: a.Recipients, FallbackURLs: a.FallbackURLs,
		}
	}
	return nil
}

func addAlertRoutes(st *store.Store, doc *document) error {
	rows, err := st.ListAlertRoutes()
	if err != nil {
		return err
	}
	for _, r := range rows {
		doc.AlertRoutes = append(doc.AlertRoutes, config.AlertRoute{Match: r.Selector, Alerts: r.Alerts, Replace: r.Replace})
	}
	return nil
}

func addAgents(st *store.Store, doc *document) error {
	rows, err := st.ListAgents()
	if err != nil {
		return fmt.Errorf("listing agents: %w", err)
	}
	for _, a := range rows {
		poll, _ := config.ParseDuration(a.PollInterval)
		stale, _ := config.ParseDuration(a.StaleAfter)
		doc.Agents = append(doc.Agents, config.Agent{
			Site: a.Site, URL: a.URL, Token: a.Token, PollInterval: poll, StaleAfter: stale,
		})
	}
	return nil
}

func addServices(st *store.Store, doc *document) error {
	rows, err := st.ListServices()
	if err != nil {
		return fmt.Errorf("listing services: %w", err)
	}
	for _, sv := range rows {
		members, err := st.ServiceMembers(sv.ID)
		if err != nil {
			return fmt.Errorf("service %q members: %w", sv.Name, err)
		}
		out := config.Service{Name: sv.Name, Title: sv.Title}
		for _, m := range members {
			out.Members = append(out.Members, config.ServiceMember{Site: m.Site, Monitor: m.Monitor})
		}
		doc.Services = append(doc.Services, out)
	}
	return nil
}

func addStatusPages(st *store.Store, doc *document) error {
	pages, err := st.ListStatusPages()
	if err != nil {
		return fmt.Errorf("listing status pages: %w", err)
	}
	for _, p := range pages {
		services, err := st.PageServices(p.ID)
		if err != nil {
			return fmt.Errorf("status page %q services: %w", p.Slug, err)
		}
		monitors, err := st.PageMonitors(p.ID)
		if err != nil {
			return fmt.Errorf("status page %q probes: %w", p.Slug, err)
		}
		doc.StatusPages = append(doc.StatusPages, config.StatusPage{
			Slug: p.Slug, Title: p.Title, Default: p.IsDefault,
			Services: services, Monitors: monitors,
		})
	}
	return nil
}
