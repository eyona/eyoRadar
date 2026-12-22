//go:build demo

package web

// Demo server for UI work: a seeded database, no probe ever runs. Serves on
// $DEMO_ADDR (default 127.0.0.1:8099) until killed. Every request is logged in
// as ?as=<user> (admin by default; "acme" is a user scoped to clients/acme), so
// a headless browser can screenshot authenticated pages.
//
//	go test -tags demo -run TestDemoServe -timeout 0 ./internal/web/

import (
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/perf"
	"eyoradar/internal/store"
)

func TestDemoServe(t *testing.T) {
	m := func(name, typ, cat, grp string) config.Monitor {
		return config.Monitor{Name: name, Type: typ, Category: cat, Group: grp, URL: "https://" + name + ".example.com"}
	}
	timed := func(mon config.Monitor) config.Monitor {
		mon.Timings, mon.CacheBust = config.Duration(15*time.Minute), true
		mon.Vitals = config.Duration(time.Hour)
		return mon
	}
	cfg := &config.Config{
		Site: "paris", Consolidation: "all-up", SiteTitle: "eyoRadar",
		Agents: []config.Agent{{Site: "edge-fra", URL: "http://x", Token: "t", StaleAfter: config.Duration(time.Hour)}},
		Monitors: []config.Monitor{
			m("pg-main", "postgres", "", "Databases"),
			m("pg-replica", "postgres", "", "Databases"),
			m("redis-cache", "redis", "", "Databases"),
			m("es-logs", "elasticsearch", "", "Databases"),
			m("intranet", "http", "", "Web"),
			m("grafana", "http", "", "Web"),
			m("gitlab", "http", "", "Web"),
			m("dns-resolver", "dns", "", "Network"),
			m("fw-carp", "carp", "", "Network"),
			m("core-router", "ping", "", "Network"),
			timed(m("acme-web", "http", "Clients", "Acme")),
			m("acme-api", "http", "Clients", "Acme"),
			m("acme-ws", "websocket", "Clients", "Acme"),
			timed(m("globex-web", "http", "Clients", "Globex")),
			m("globex-smtp", "smtp", "Clients", "Globex"),
		},
		Services: []config.Service{
			{Name: "acme-web", Members: []config.ServiceMember{{Site: "paris", Monitor: "acme-web"}, {Site: "edge-fra", Monitor: "acme-web"}}},
			{Name: "gitlab", Members: []config.ServiceMember{{Site: "paris", Monitor: "gitlab"}, {Site: "edge-fra", Monitor: "gitlab"}}},
		},
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "demo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Six hours of results every 2 minutes. Each probe has its own latency
	// profile; a few carry a story (an outage, a flapping link, a warning).
	rng := rand.New(rand.NewSource(42))
	now := time.Now()
	type story struct {
		base     float64 // ms
		down     func(age time.Duration) bool
		warn     string
		flapRate float64
	}
	stories := map[string]story{
		"pg-main":      {base: 3},
		"pg-replica":   {base: 4},
		"redis-cache":  {base: 1},
		"es-logs":      {base: 45},
		"intranet":     {base: 80},
		"grafana":      {base: 120},
		"gitlab":       {base: 210},
		"dns-resolver": {base: 12, flapRate: .04},
		"fw-carp":      {base: 30},
		"core-router":  {base: 2},
		"acme-web":     {base: 160},
		"acme-api":     {base: 95, down: func(a time.Duration) bool { return a < 9*time.Minute }},
		"acme-ws":      {base: 60, warn: "certificate expires in 9 days (2026-10-15)"},
		"globex-web":   {base: 240, down: func(a time.Duration) bool { return a > 3*time.Hour && a < 3*time.Hour+20*time.Minute }},
		"globex-smtp":  {base: 140},
	}
	insert := func(site, name string, s story, factor float64) {
		for age := 6 * time.Hour; age >= 0; age -= 2 * time.Minute {
			at := now.Add(-age)
			wave := 1 + .25*math.Sin(float64(at.Unix())/1800)
			lat := time.Duration(s.base * factor * wave * (0.8 + .4*rng.Float64()) * float64(time.Millisecond))
			ok := !(s.down != nil && s.down(age)) && rng.Float64() >= s.flapRate
			msg := ""
			if !ok {
				msg = "connection refused"
			}
			st.InsertResultFull(site, name, at, ok, ok && s.warn != "", lat, map[bool]string{true: s.warn, false: msg}[ok])
		}
	}
	for name, s := range stories {
		insert("paris", name, s, 1)
	}
	insert("edge-fra", "acme-web", stories["acme-web"], 1.6)
	insert("edge-fra", "gitlab", stories["gitlab"], 1.9)
	st.OpenIncident("paris", "acme-api", "connection refused", now.Add(-9*time.Minute))
	st.OpenIncident("paris", "globex-web", "HTTP 502", now.Add(-200*time.Minute))
	st.ResolveIncident("paris", "globex-web", now.Add(-180*time.Minute))
	st.OpenIncident("paris", "dns-resolver", "i/o timeout", now.Add(-5*time.Hour))
	st.ResolveIncident("paris", "dns-resolver", now.Add(-5*time.Hour+4*time.Minute))
	st.RollupHourlySince(now.Add(-7 * time.Hour))

	// A day of timings every 15 minutes. globex-web regresses after a
	// deployment 8 hours ago: the server time roughly doubles.
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	timings := func(site, name string, server, rtt float64, mep time.Duration) {
		for age := 24 * time.Hour; age >= 0; age -= 15 * time.Minute {
			srv := server * (0.85 + .3*rng.Float64())
			if mep > 0 && age < mep {
				srv *= 2.1
			}
			row := store.TimingRow{
				Time: now.Add(-age), Status: 200, Proto: "HTTP/2.0",
				DNS: ms(1 + 3*rng.Float64()), Connect: ms(rtt * (0.9 + .2*rng.Float64())),
				TLS: ms(2 * rtt * (0.9 + .2*rng.Float64())), Server: ms(srv),
				Transfer: ms(15 + 10*rng.Float64()), Bytes: 61 << 10, Cache: "X-Drupal-Cache: MISS; Age: 0",
			}
			row.Total = row.DNS + row.Connect + row.TLS + row.Server + row.Transfer
			st.InsertTiming(site, name, row)
		}
	}
	timings("paris", "acme-web", 140, 4, 0)
	timings("edge-fra", "acme-web", 140, 18, 0)
	timings("paris", "globex-web", 180, 5, 8*time.Hour)

	// Drift references: acme's learned from the whole day (steady), globex's
	// learned before its deployment (now drifting), and a fresh observation.
	learn := func(site, name string, from, to time.Time, drifting bool) {
		rows, _ := st.TimingsSince(site, name, from)
		var in []store.TimingRow
		for _, r := range rows {
			if r.Time.Before(to) {
				in = append(in, r)
			}
		}
		b, _ := perf.Learn(perf.Defaults(), in)
		b.Site, b.Monitor, b.ComputedAt = site, name, to
		st.StartObservation(site, name, perf.Signature("https://"+name+".example.com", true), from, "")
		st.SaveBaseline(b)
		st.SetDrifting(site, name, drifting)
	}
	learn("paris", "acme-web", now.Add(-24*time.Hour), now.Add(-time.Minute), false)
	learn("edge-fra", "acme-web", now.Add(-24*time.Hour), now.Add(-time.Minute), false)
	learn("paris", "globex-web", now.Add(-24*time.Hour), now.Add(-9*time.Hour), true)
	st.SetPerfDrift(store.PerfDrift{Scope: "group", Key: "clients/acme", Pct: 30, UpdatedBy: "acme", UpdatedAt: now.Add(-2 * time.Hour)})

	// Lab Core Web Vitals, hourly for a day: acme steady; globex ships a 4 MB
	// hero image without dimensions with a deployment 6 hours ago.
	vitals := func(name string, lcp, cls float64, kb int64, mep time.Duration) {
		var rows []store.VitalsRow
		// The last run is 70 minutes old: the pages are due, so a local worker
		// has something to measure at once.
		for age := 24*time.Hour + 10*time.Minute; age >= 70*time.Minute; age -= time.Hour {
			r := store.VitalsRow{Site: "lab", Monitor: name, Profile: "mobile", Time: now.Add(-age), Runs: 3,
				LCP: ms(lcp * (0.92 + .16*rng.Float64())), LCPSpread: ms(120 + 80*rng.Float64()), CLS: cls,
				FCP: ms(lcp * .55), TTFB: ms(220), PageBytes: kb << 10, Requests: 48, Images: 11,
				ImageBytes: (kb / 2) << 10, LargestImage: "https://" + name + ".example.com/img/banner.webp", LargestBytes: 180 << 10,
				Took: time.Duration(float64(kb)/1400*45*(0.9+.2*rng.Float64())) * time.Second}
			if mep > 0 && age < mep {
				r.LCP, r.CLS, r.PageBytes = ms(lcp*1.9*(0.92+.16*rng.Float64())), 0.21, (kb+4300)<<10
				r.LargestImage, r.LargestBytes = "https://"+name+".example.com/img/hero-2026.jpg", 4300<<10
				r.NoDims, r.NoDimsList = 1, []string{"https://" + name + ".example.com/img/hero-2026.jpg"}
			}
			st.InsertVitals(r)
			rows = append(rows, r)
		}
		var before []store.VitalsRow
		for _, r := range rows {
			if mep == 0 || r.Time.Before(now.Add(-mep)) {
				before = append(before, r)
			}
		}
		ref, _ := perf.LearnVitals(perf.Defaults(), time.Hour, before)
		ref.Site, ref.Monitor, ref.Profile, ref.ComputedAt = "lab", name, "mobile", now.Add(-mep-time.Hour)
		st.StartVitalsObservation("lab", name, "mobile", "https://"+name+".example.com", now.Add(-25*time.Hour), "")
		st.SaveVitalsReference(ref)
		if mep > 0 {
			st.SetVitalsAlerts("lab", name, "mobile", []string{perf.VitalsCLS, perf.VitalsLCP, perf.VitalsNoDims, perf.VitalsWeight})
		}
	}
	vitals("acme-web", 1900, 0.02, 1400, 0)
	vitals("globex-web", 2100, 0.03, 1700, 6*time.Hour)
	// The lab worker that measured them, as /admin/perf shows it.
	st.TouchLabWorker("lab", now)
	for _, m := range []string{"acme-web", "globex-web"} {
		st.AssignVitals(store.VitalsAssignment{Monitor: m, Worker: "lab", At: now.Add(-25 * time.Hour), Reason: "least loaded"})
	}

	st.CreateStatusPage("acme", "Acme — service status")
	if page, err := st.GetStatusPage("acme"); err == nil {
		st.AddPageService(page.ID, "acme-web")
		st.AddPageMonitor(page.ID, "acme-api")
		st.AddPageMonitor(page.ID, "acme-ws")
	}

	// Status modules, one per look; localhost:8174 is the one site allowed.
	lines := []store.EmbedRow{{Label: "web", Detail: "nginx - haproxy", Target: "service:gitlab"}, {Label: "mail", Detail: "smtp - antispam", Target: "probe:globex-smtp"},
		{Label: "dns", Detail: "résolveurs", Target: "probe:dns-resolver"}, {Label: "données", Detail: "postgresql", Target: "probe:pg-main"}, {Label: "réseau", Detail: "routeurs", Target: "probe:core-router"}}
	for _, e := range []store.Embed{{Slug: "terminal", Look: "terminal", Colors: "dark", Accent: "#4ade80", ConfirmMin: 15, Rows: lines},
		{Slug: "panel", Look: "panel", Colors: "dark", ConfirmMin: 15, Rows: lines}, {Slug: "light", Look: "panel", Colors: "light", ConfirmMin: 15, Rows: lines},
		{Slug: "minimal", Look: "minimal", Colors: "light", Accent: "#2f55c8", ConfirmMin: 15, Rows: lines}, {Slug: "badge", Look: "badge", Colors: "dark", ConfirmMin: 15, Rows: lines},
		{Slug: "outage", Look: "terminal", Colors: "dark", Accent: "#4ade80", ConfirmMin: 5, Rows: append([]store.EmbedRow{{Label: "api", Detail: "passerelle", Target: "probe:acme-api"}}, lines[:3]...)}} {
		e.Title, e.Lang, e.Uptime, e.Enabled, e.Origins = "supervision", "fr", true, true, []string{"http://localhost:8174"}
		st.CreateEmbed(e, now)
	}

	tokens := map[string]string{}
	for _, u := range []struct{ name, role, scope string }{{"admin", "admin", ""}, {"acme", "user", "clients/acme"}} {
		hash, _ := auth.HashPassword("password1")
		st.CreateUser(u.name, hash, u.role, now)
		st.SetUserScope(u.name, u.scope)
		usr, _ := st.GetUser(u.name)
		tokens[u.name] = "demo-" + u.name
		st.CreateSession(tokens[u.name], usr.ID, now.Add(24*time.Hour))
	}

	// A lab worker token (scope vitals), so a local pagespeed can report:
	// PAGESPEED_TOKEN=demo-lab EYORADAR_URL=http://127.0.0.1:8099 pagespeed -once
	st.CreateAPIToken("demo-lab", "demo-lab", []string{"vitals"}, "admin", now)

	// Alert channels and a client route, for the /admin/alerts page.
	st.UpsertAlert(store.AlertRow{Name: "ops-signal", Type: "signal", URL: "https://signal.example.com/v2/send", Number: "+33600000000", Recipients: []string{"+33611111111"}})
	st.UpsertAlert(store.AlertRow{Name: "slack-acme", URL: "slack://xoxb:${SLACK_ACME_TOKEN}@C07ABCD1234?botname=eyoRadar"})
	st.UpsertAlertRoute(store.AlertRouteRow{Selector: "clients/acme", Alerts: []string{"slack-acme"}})
	st.UpsertAlertRoute(store.AlertRouteRow{Selector: "clients/initech", Alerts: []string{"slack-acme"}, Replace: true})
	cfg.Alerts = map[string]config.Alert{"ops-signal": {}, "slack-acme": {}}
	cfg.AlertRoutes = []config.AlertRoute{{Match: "clients/acme", Alerts: []string{"slack-acme"}}, {Match: "clients/initech", Alerts: []string{"slack-acme"}, Replace: true}}

	// The admin pages need a probe manager: a fake one over the demo probes.
	probes := newFakeProbes()
	for _, mon := range cfg.Monitors {
		y, _ := config.MarshalMonitor(mon)
		probes.yaml[mon.Name] = string(y)
		st.UpsertMonitor(mon.Name, mon.Type, mon.Group, string(y))
	}

	srv, err := New(func() *config.Config { return cfg }, st, probes)
	if err != nil {
		t.Fatal(err)
	}
	addr := os.Getenv("DEMO_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8099"
	}
	t.Logf("demo on http://%s", addr)
	srv.allowFraming = true // README: phone layouts are checked in a 375px iframe
	h := srv.Handler()
	t.Fatal(http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		as := r.URL.Query().Get("as")
		if as == "" {
			as = "admin"
		}
		if r.URL.Query().Get("as") != "anon" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tokens[as]})
		}
		h.ServeHTTP(w, r)
	})))
}
