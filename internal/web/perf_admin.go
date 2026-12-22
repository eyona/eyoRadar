package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/perf"
	"eyoradar/internal/store"
)

// SetVersion sets the release shown to logged-in users in the footer.
func (s *Server) SetVersion(v string) { s.version = v }

// SetPerfReset wires the hub's drift tracker: a reset then clears an open
// warning on the probe's channels. Without it, a reset only restarts the
// observation.
func (s *Server) SetPerfReset(f func(monitor, by string) error) { s.perfReset = f }

// backTo returns a same-site path to return to after a form, "/" otherwise.
// Browsers drop tabs and newlines from a Location, so "/\t/evil.example"
// would land on //evil.example: no control character at all, and the path
// must parse with neither scheme nor host.
func backTo(r *http.Request) string {
	b := r.PostFormValue("back")
	if !strings.HasPrefix(b, "/") || strings.HasPrefix(b, "//") || strings.ContainsAny(b, "\\") {
		return "/"
	}
	for _, c := range b {
		if c < 0x20 || c == 0x7f {
			return "/"
		}
	}
	if u, err := url.Parse(b); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return b
}

// tunableMonitor resolves the probe a drift form is about, if the viewer may
// see it — and whoever may see a probe may tune its drift alert: that is what
// lets a client account own the threshold of its sites.
func (s *Server) tunableMonitor(r *http.Request) (config.Monitor, bool) {
	name := r.PostFormValue("monitor")
	m, ok := monitorNamed(s.conf(), name)
	if !ok || (m.Timings == 0 && m.Vitals == 0) || !requestScope(r).monitor(s.conf(), name) {
		return config.Monitor{}, false
	}
	return m, true
}

// perfThreshold sets or clears a drift threshold, for the probe or its whole
// group. An empty or 0 percentage removes it (the probe then inherits).
func (s *Server) perfThreshold(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	r.ParseForm()
	m, ok := s.tunableMonitor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	pct := 0
	if v := strings.TrimSpace(r.PostFormValue("pct")); v != "" {
		n, err := strconv.Atoi(strings.TrimSuffix(v, "%"))
		if err != nil || n < 0 || n > 500 {
			http.Error(w, "drift must be a percentage between 1 and 500 (empty to inherit)", http.StatusBadRequest)
			return
		}
		pct = n
	}
	d := store.PerfDrift{Scope: "probe", Key: m.Name, Pct: pct, UpdatedBy: currentUser(r).Username, UpdatedAt: time.Now()}
	if r.PostFormValue("scope") == "group" {
		d.Scope, d.Key = "group", config.GroupSelector(m.Category, m.Group)
		if d.Key == "" {
			http.Error(w, "this probe has no group", http.StatusBadRequest)
			return
		}
	}
	if err := s.st.SetPerfDrift(d); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, backTo(r), http.StatusSeeOther)
}

// perfResetBaseline restarts a probe's reference on every node.
func (s *Server) perfResetBaseline(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	r.ParseForm()
	m, ok := s.tunableMonitor(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	by := currentUser(r).Username
	reset := s.perfReset
	if reset == nil {
		reset = func(monitor, by string) error { return s.st.ResetMonitorBaselines(monitor, time.Now(), by) }
	}
	if err := reset(m.Name, by); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, backTo(r), http.StatusSeeOther)
}

// ---------- /admin/perf ----------

type adminPerfData struct {
	Title      string
	Nav        Nav
	Error      string
	Saved      bool
	Params     perf.Params
	Defaults   perf.Params
	Thresholds []store.PerfDrift
	Refs       []adminPerfRef
	Lab        *labView // nil when no probe has vitals
}

// adminPerfRef is one (probe, node) reference in the admin overview.
type adminPerfRef struct {
	Monitor, Site string
	State         string // observing | learned | drifting
	Since         time.Time
	Server, Noise string
	Samples       int
	Cache         string
	Judge         bool
}

func (s *Server) adminPerf(w http.ResponseWriter, r *http.Request) {
	s.renderAdminPerf(w, r, "", nil)
}

func (s *Server) renderAdminPerf(w http.ResponseWriter, r *http.Request, errMsg string, form *perf.Params) {
	p, err := perf.LoadParams(s.st)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if form != nil {
		p = *form // a rejected form comes back as typed
	}
	ths, _ := s.st.ListPerfDrift()
	all, _ := s.st.ListBaselines()
	judges := map[string]string{}
	byMon := map[string][]store.PerfBaseline{}
	for _, b := range all {
		byMon[b.Monitor] = append(byMon[b.Monitor], b)
	}
	for mon, bs := range byMon {
		judges[mon], _ = perf.Judge(bs)
	}
	var refs []adminPerfRef
	for _, b := range all {
		ref := adminPerfRef{Monitor: b.Monitor, Site: b.Site, Since: b.StartedAt, Samples: b.Samples,
			Cache: b.CacheClass, Judge: judges[b.Monitor] == b.Site}
		switch {
		case b.Observing():
			ref.State = "observing"
		case b.Drifting:
			ref.State, ref.Since = "drifting", b.ComputedAt
		default:
			ref.State, ref.Since = "learned", b.ComputedAt
		}
		if !b.Observing() {
			ref.Server, ref.Noise = fmtPhase(b.Server), fmtPhase(b.ServerNoise)
		}
		refs = append(refs, ref)
	}
	lab, err := s.labView(time.Now())
	if err != nil {
		slog.Error("lab workers view", "error", err)
	}
	s.render(w, s.perfAdminTmpl, "layout", adminPerfData{
		Title: "Web performance — " + s.conf().SiteTitle, Nav: s.navFor(r), Error: errMsg,
		Saved: r.URL.Query().Get("saved") == "1", Params: p, Defaults: perf.Defaults(),
		Thresholds: ths, Refs: refs, Lab: lab,
	})
}

func (s *Server) adminPerfParams(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	var errs []string
	num := func(field string) int {
		v := strings.TrimSpace(r.PostFormValue(field))
		n, err := strconv.Atoi(strings.TrimSuffix(v, "%"))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %q is not a whole number", field, v))
		}
		return n
	}
	dur := func(field string) time.Duration {
		v := strings.TrimSpace(r.PostFormValue(field))
		d, err := config.ParseDuration(v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %q is not a duration (e.g. 24h, 30m, 10ms)", field, v))
		}
		return d.D()
	}
	p := perf.Params{
		DefaultDrift: num("default_drift"), Observation: dur("observation"), MinSamples: num("min_samples"),
		Recent: dur("recent"), MinRecent: num("min_recent"), MinFloor: dur("min_floor"), ClearPct: num("clear_pct"),
	}
	if len(errs) == 0 {
		if err := p.Validate(); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		s.renderAdminPerf(w, r, strings.Join(errs, "; "), &p)
		return
	}
	if err := s.st.SavePerfParams(store.PerfParams{
		DefaultDrift: p.DefaultDrift, Observation: p.Observation, MinSamples: p.MinSamples,
		Recent: p.Recent, MinRecent: p.MinRecent, MinFloor: p.MinFloor, ClearPct: p.ClearPct,
	}); err != nil {
		s.renderAdminPerf(w, r, "Could not save the parameters.", &p)
		return
	}
	http.Redirect(w, r, "/admin/perf?saved=1", http.StatusSeeOther)
}

func (s *Server) adminPerfThresholdDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.SetPerfDrift(store.PerfDrift{Scope: r.PostFormValue("scope"), Key: r.PostFormValue("key")}); err != nil {
		s.renderAdminPerf(w, r, "Could not remove the threshold.", nil)
		return
	}
	http.Redirect(w, r, "/admin/perf", http.StatusSeeOther)
}

// fmtParamDur renders a parameter duration for an input: "24h", "30m", "10ms"
// rather than Go's "24h0m0s".
func fmtParamDur(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
