package web

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// A status module is the only page another site may frame, and only the sites
// it names: the browser enforces the list (frame-ancestors). It is public, so
// it says little: the operator's own labels, a state, an availability figure.
// Never a probe's name, address, latency or error.

const (
	embedCacheFor  = 30 * time.Second
	embedStaleMin  = 5 * time.Minute // a local result older than this (or 3 intervals) says nothing
	embedUptimeFor = 30 * 24 * time.Hour
)

// embedText is the module's wording, per language.
type embedText struct {
	AllOK, Outage, Maint, Partial, NoData string
	OK, Down, RowMaint, Unknown           string
	Uptime, Updated, Decimal              string
}

var embedTexts = map[string]embedText{
	"en": {"All systems operational", "Service disruption", "Maintenance in progress", "Partial data", "Data unavailable",
		"ok", "disrupted", "maintenance", "no data", "30-day uptime %s%%", "Updated %s ago", "."},
	"fr": {"Tout est opérationnel", "Perturbation en cours", "Maintenance en cours", "Données partielles", "Données indisponibles",
		"ok", "perturbé", "maintenance", "indisponible", "Disponibilité 30 j : %s %%", "Actualisé il y a %s", ","},
}

type embedRowView struct {
	Label, Detail string
	State         string // ok | down | maint | unknown
	Text          string
}

type embedView struct {
	Title, Lang, Look, Colors, Accent string
	State, Headline                   string
	Rows                              []embedRowView
	Uptime, Updated                   string
	origins                           []string
}

// embedCache keeps each module's view for embedCacheFor: whatever the traffic
// of the sites that show it, the database sees one computation per period.
type embedCache struct {
	mu sync.Mutex
	m  map[string]embedCached
}

type embedCached struct {
	view embedView
	at   time.Time
}

// forget drops a module's view, so a change in the admin shows at once.
func (c *embedCache) forget(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, slug)
}

func (s *Server) cachedEmbed(slug string) (embedView, bool) {
	c := &s.embeds
	c.mu.Lock() // held while computing: concurrent visitors wait for one result
	defer c.mu.Unlock()
	if hit, ok := c.m[slug]; ok && time.Since(hit.at) < embedCacheFor {
		return hit.view, true
	}
	e, err := s.st.GetEmbed(slug)
	if err != nil || !e.Enabled {
		delete(c.m, slug)
		return embedView{}, false
	}
	v := s.embedView(e, time.Now())
	if c.m == nil {
		c.m = map[string]embedCached{}
	}
	c.m[slug] = embedCached{v, time.Now()}
	return v, true
}

// embedPage serves a module. It reads no session: every visitor gets the same.
func (s *Server) embedPage(w http.ResponseWriter, r *http.Request) {
	v, ok := s.cachedEmbed(r.PathValue("slug"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	// A site with its own light/dark switch says which one it shows.
	if m := r.URL.Query().Get("colors"); m == "light" || m == "dark" {
		v.Colors = m
	}
	hd := w.Header()
	hd.Del("X-Frame-Options") // it knows no list of sites; frame-ancestors does
	hd.Set("Content-Security-Policy", embedCSP(v.origins))
	hd.Set("Cache-Control", "no-cache")
	s.render(w, s.embedTmpl, "embed", v)
}

// embedCSP lets the listed sites frame the page, plus this node for the admin
// preview, and keeps the page to its own style and script.
func embedCSP(origins []string) string {
	return "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; " +
		"base-uri 'none'; form-action 'none'; frame-ancestors " + strings.Join(append([]string{"'self'"}, origins...), " ")
}

// embedView computes a module: each line's state, the headline, the figures.
func (s *Server) embedView(e store.Embed, now time.Time) embedView {
	t, ok := embedTexts[e.Lang]
	if !ok {
		t = embedTexts["en"]
	}
	v := embedView{Title: e.Title, Lang: e.Lang, Look: e.Look, Colors: e.Colors, Accent: e.Accent, origins: e.Origins}
	var ratios float64
	var measured int
	var oldest time.Time
	count := map[string]int{}
	for _, row := range e.Rows {
		members, ok := s.embedMembers(row.Target)
		if !ok {
			continue // nothing measures it any more: the line goes, it does not stay ok
		}
		state, seen := s.embedState(members, time.Duration(e.ConfirmMin)*time.Minute, now)
		count[state]++
		text := map[string]string{"ok": t.OK, "down": t.Down, "maint": t.RowMaint, "unknown": t.Unknown}[state]
		v.Rows = append(v.Rows, embedRowView{row.Label, row.Detail, state, text})
		if !seen.IsZero() && (oldest.IsZero() || seen.Before(oldest)) {
			oldest = seen
		}
		if r, hours, err := s.st.ConsolidatedUptimes(members, []time.Time{now.Add(-embedUptimeFor)}, s.conf().Consolidation); err != nil {
			slog.Error("embed uptime", "embed", e.Slug, "error", err)
		} else if hours[0] > 0 {
			ratios += r[0]
			measured++
		}
	}
	switch {
	case count["down"] > 0:
		v.State, v.Headline = "down", t.Outage
	case count["unknown"] == len(v.Rows): // no line at all included
		v.State, v.Headline = "unknown", t.NoData
	case count["unknown"] > 0:
		v.State, v.Headline = "unknown", t.Partial
	case count["maint"] > 0:
		v.State, v.Headline = "maint", t.Maint
	default:
		v.State, v.Headline = "ok", t.AllOK
	}
	if e.Uptime && measured > 0 {
		// rounded down: 99.999 % is not 100 %
		pct := fmt.Sprintf("%.2f", math.Floor(ratios/float64(measured)*10000+1e-6)/100)
		v.Uptime = fmt.Sprintf(t.Uptime, strings.Replace(pct, ".", t.Decimal, 1))
	}
	if !oldest.IsZero() {
		v.Updated = fmt.Sprintf(t.Updated, fmtAge(max(now.Sub(oldest), 0)))
	}
	return v
}

// embedMembers resolves a line's target to the probes that measure it.
func (s *Server) embedMembers(target string) ([]store.Target, bool) {
	cfg := s.conf()
	kind, name, _ := strings.Cut(target, ":")
	switch kind {
	case "service":
		for _, sv := range cfg.Services {
			if sv.Name == name && len(sv.Members) > 0 {
				out := make([]store.Target, 0, len(sv.Members))
				for _, m := range sv.Members {
					out = append(out, store.Target{Site: m.Site, Monitor: m.Monitor})
				}
				return out, true
			}
		}
	case "probe":
		if slices.ContainsFunc(cfg.Monitors, func(m config.Monitor) bool { return m.Name == name }) {
			return []store.Target{{Site: cfg.Site, Monitor: name}}, true
		}
	}
	return nil, false
}

// embedState is a line's public state, and when its oldest usable result was
// taken. An outage shows once it has lasted confirm; before that the line
// keeps saying ok, a restart is not news.
func (s *Server) embedState(members []store.Target, confirm time.Duration, now time.Time) (state string, seen time.Time) {
	var downSince []time.Time
	considered, maint := 0, 0
	for _, m := range members {
		if s.underMaintenance(m.Monitor) {
			maint++
			continue
		}
		st, last, _ := s.siteStatus(s.siteInfoFor(m.Site), m.Monitor)
		if st == "pending" || st == "stale" || now.Sub(last.Time) > s.embedStaleAfter(m) {
			continue
		}
		considered++
		if seen.IsZero() || last.Time.Before(seen) {
			seen = last.Time
		}
		if st == "down" {
			downSince = append(downSince, s.downSince(m, last.Time))
		}
	}
	if considered == 0 {
		if maint > 0 {
			return "maint", seen
		}
		return "unknown", seen
	}
	// The line went down when enough members had: walk them in that order.
	slices.SortFunc(downSince, time.Time.Compare)
	for i, since := range downSince {
		if !config.ConsolidatedUp(s.conf().Consolidation, considered-i-1, considered) {
			if now.Sub(since) >= confirm {
				return "down", seen
			}
			break
		}
	}
	return "ok", seen
}

// embedStaleAfter is how old a result may be before it says nothing. An
// agent's have their own limit already (siteStatus).
func (s *Server) embedStaleAfter(m store.Target) time.Duration {
	limit := embedStaleMin
	for _, mon := range s.conf().Monitors {
		if mon.Name == m.Monitor {
			limit = max(limit, 3*mon.Interval.D())
		}
	}
	return limit
}

// downSince is when a failing member started to: its open incident, or its
// current run of failures when none is open yet.
func (s *Server) downSince(m store.Target, last time.Time) time.Time {
	since := last
	if rows, err := s.st.RecentResults(m.Site, m.Monitor, tickCount); err == nil {
		for _, r := range rows { // newest first
			if r.OK {
				break
			}
			since = r.Time
		}
	}
	if start, open, err := s.st.OpenIncidentStart(m.Site, m.Monitor); err == nil && open && start.Before(since) {
		since = start
	}
	return since
}
