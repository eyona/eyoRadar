package web

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// The SLA report: consolidated availability per calendar month for a service
// or a probe group (a client's probes), computed with the SAME policy as the
// live badge from the exact hourly counters — plus the incident log for the
// narrative and a CSV of the counters themselves, so every delivered
// percentage can be re-derived by the client.

type slaMemberRow struct {
	Site    string
	Monitor string
	Uptime  string
	Checks  int
}

type slaReport struct {
	Kind         string // "service" | "group"
	Name         string
	Policy       string
	Month        string
	Consolidated string
	DowntimeMin  string
	HoursData    int // hour buckets that actually held measurements
	HoursWindow  int // hours elapsed in the window (partial for the running month)
	Members      []slaMemberRow
	Incidents    []IncidentView
	// Maintenance lists the windows overlapping the month: their checks are
	// left out of every figure above, so the report names them.
	Maintenance []slaMaintRow
	NoData      bool
}

type slaMaintRow struct {
	Monitor string
	MaintWindow
}

type adminSLAData struct {
	Title    string
	Nav      Nav
	Services []string
	Groups   []string
	Months   []string
	Target   string // "s:<service>" | "g:<group>"
	Month    string
	Report   *slaReport
	Error    string
}

func (s *Server) adminSLA(w http.ResponseWriter, r *http.Request) {
	cfg := s.conf()
	d := adminSLAData{Title: "SLA — " + cfg.SiteTitle, Nav: s.navFor(r), Months: lastMonths(12)}
	for i := range cfg.Services {
		d.Services = append(d.Services, cfg.Services[i].Name)
	}
	d.Groups = groupNames(cfg.Monitors)
	d.Target, d.Month = r.URL.Query().Get("target"), r.URL.Query().Get("month")
	if d.Target == "" { // pre-group links used service=<name>
		if svc := r.URL.Query().Get("service"); svc != "" {
			d.Target = "s:" + svc
		}
	}
	if d.Target == "" || d.Month == "" {
		s.render(w, s.slaTmpl, "layout", d)
		return
	}

	// Month boundaries in server time — the timezone the operator's contract
	// most plausibly speaks; the CSV buckets are UTC-stamped regardless.
	from, err := time.ParseInLocation("2006-01", d.Month, time.Local)
	kind, name, found := strings.Cut(d.Target, ":")
	if err != nil || !found {
		d.Error = "Unknown target or month."
		s.render(w, s.slaTmpl, "layout", d)
		return
	}
	to := from.AddDate(0, 1, 0)

	var (
		rep     *slaReport
		targets []store.Target
	)
	switch kind {
	case "s":
		var svc *config.Service
		for i := range cfg.Services {
			if cfg.Services[i].Name == name {
				svc = &cfg.Services[i]
				break
			}
		}
		if svc == nil {
			d.Error = "Unknown service."
			s.render(w, s.slaTmpl, "layout", d)
			return
		}
		for _, m := range svc.Members {
			targets = append(targets, store.Target{Site: m.Site, Monitor: m.Monitor})
		}
		if r.URL.Query().Get("format") != "csv" {
			rep, err = s.buildServiceSLA(name, cfg.Consolidation, d.Month, targets, from, to)
		}
	case "g":
		targets, err = s.groupTargets(cfg, name)
		if err == nil && targets == nil {
			d.Error = "Unknown group (or no measurements yet)."
			s.render(w, s.slaTmpl, "layout", d)
			return
		}
		if err == nil && r.URL.Query().Get("format") != "csv" {
			rep, err = s.buildGroupSLA(name, cfg.Consolidation, d.Month, targets, from, to)
		}
	default:
		d.Error = "Unknown target or month."
		s.render(w, s.slaTmpl, "layout", d)
		return
	}
	if err != nil {
		slog.Error("sla report", "target", d.Target, "error", err)
		d.Error = "Could not compute the report."
		s.render(w, s.slaTmpl, "layout", d)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		s.slaCSV(w, name, d.Month, targets, from, to)
		return
	}
	d.Report = rep
	s.render(w, s.slaTmpl, "layout", d)
}

// groupTargets lists the (site, monitor) pairs that have measured for the
// group's probes — deployed copies on agent sites included. nil (no error)
// means the group doesn't exist or nothing has reported yet.
func (s *Server) groupTargets(cfg *config.Config, group string) ([]store.Target, error) {
	inGroup := map[string]bool{}
	for i := range cfg.Monitors {
		if cfg.Monitors[i].Group == group {
			inGroup[cfg.Monitors[i].Name] = true
		}
	}
	if len(inGroup) == 0 {
		return nil, nil
	}
	all, err := s.st.ResultTargets()
	if err != nil {
		return nil, err
	}
	var out []store.Target
	for _, t := range all {
		if inGroup[t.Monitor] {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Server) buildServiceSLA(name, policy, month string, targets []store.Target, from, to time.Time) (*slaReport, error) {
	rep := newSLAReport("service", name, policy, month, from, to)
	ratio, hours, err := s.st.ConsolidatedUptimeRange(targets, from, to, policy)
	if err != nil {
		return nil, err
	}
	rep.HoursData = hours
	if hours == 0 {
		rep.NoData = true
		return rep, nil
	}
	rep.fill(ratio, hours)
	return rep, s.addMembers(rep, targets, from, to)
}

// buildGroupSLA consolidates on two levels: within one probe name, its nodes
// combine under the configured policy (a single vantage point's blip is not
// group downtime); across the group's probes it is all-up — the group counts
// as available only while every probe in it is.
func (s *Server) buildGroupSLA(name, policy, month string, targets []store.Target, from, to time.Time) (*slaReport, error) {
	rep := newSLAReport("group", name, policy+" across nodes, all-up over probes", month, from, to)
	buckets, err := s.st.MemberBuckets(targets, from, to)
	if err != nil {
		return nil, err
	}
	perHour := map[int64]map[string][]float64{} // bucket -> probe name -> per-node ratios
	for _, b := range buckets {
		if b.Total == 0 {
			continue
		}
		key := b.Bucket.UnixMilli()
		if perHour[key] == nil {
			perHour[key] = map[string][]float64{}
		}
		perHour[key][b.Monitor] = append(perHour[key][b.Monitor], float64(b.OKCount)/float64(b.Total))
	}
	rep.HoursData = len(perHour)
	if rep.HoursData == 0 {
		rep.NoData = true
		return rep, nil
	}
	var sum float64
	for _, byName := range perHour {
		worst := 1.0
		for _, ratios := range byName {
			if v := config.ConsolidateRatios(policy, ratios); v < worst {
				worst = v
			}
		}
		sum += worst
	}
	rep.fill(sum/float64(rep.HoursData), rep.HoursData)
	return rep, s.addMembers(rep, targets, from, to)
}

func newSLAReport(kind, name, policy, month string, from, to time.Time) *slaReport {
	rep := &slaReport{Kind: kind, Name: name, Policy: policy, Month: month}
	// A report on the running month covers its elapsed hours only; saying so
	// (HoursData vs HoursWindow) keeps measurement gaps visible instead of
	// silently counted as uptime.
	end := to
	if now := time.Now(); now.Before(end) {
		end = now
	}
	rep.HoursWindow = int(end.Sub(from).Hours())
	return rep
}

func (rep *slaReport) fill(ratio float64, hours int) {
	// Three decimals: SLA contracts distinguish 99.95 from 99.9.
	rep.Consolidated = fmt.Sprintf("%.3f%%", ratio*100)
	rep.DowntimeMin = strconv.Itoa(int((1-ratio)*float64(hours)*60 + 0.5))
}

// addMembers fills the per-node rows, the overlapping incidents and the
// maintenance windows left out of the figures.
func (s *Server) addMembers(rep *slaReport, targets []store.Target, from, to time.Time) error {
	seen := map[string]bool{}
	for _, m := range targets {
		if !seen[m.Monitor] {
			seen[m.Monitor] = true
			ws, err := s.st.MaintenanceOverlapping(m.Monitor, from, to)
			if err != nil {
				return err
			}
			for _, w := range ws {
				rep.Maintenance = append(rep.Maintenance, slaMaintRow{Monitor: w.Monitor,
					MaintWindow: MaintWindow{Start: w.Start, End: w.End, By: w.CreatedBy, Reason: w.Reason, EndedBy: w.EndedBy}})
			}
		}
		up, checks, err := s.st.UptimeRange(m.Site, m.Monitor, from, to)
		if err != nil {
			return err
		}
		row := slaMemberRow{Site: m.Site, Monitor: m.Monitor, Uptime: "—", Checks: checks}
		if checks > 0 {
			row.Uptime = fmt.Sprintf("%.3f%%", up*100)
		}
		rep.Members = append(rep.Members, row)

		incs, err := s.st.IncidentsOverlapping(m.Site, m.Monitor, from, to)
		if err != nil {
			return err
		}
		for _, inc := range incs {
			rep.Incidents = append(rep.Incidents, incidentView(inc))
		}
	}
	return nil
}

// slaCSV streams the hourly counters behind the report — the auditable source
// a delivered percentage can be re-derived from.
func (s *Server) slaCSV(w http.ResponseWriter, name, month string, targets []store.Target, from, to time.Time) {
	rows, err := s.st.MemberBuckets(targets, from, to)
	if err != nil {
		http.Error(w, "could not read the counters", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="sla-`+name+`-`+month+`.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"site", "monitor", "bucket_utc", "ok_count", "total"})
	for _, r := range rows {
		cw.Write([]string{r.Site, r.Monitor, r.Bucket.UTC().Format(time.RFC3339),
			strconv.FormatInt(r.OKCount, 10), strconv.FormatInt(r.Total, 10)})
	}
	cw.Flush()
}

// groupNames returns the distinct non-empty probe groups, sorted.
func groupNames(monitors []config.Monitor) []string {
	seen := map[string]bool{}
	var out []string
	for i := range monitors {
		if g := monitors[i].Group; g != "" && !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out
}

// lastMonths lists the current month and the n-1 before it, newest first.
// Anchored on the 1st: AddDate from a month-end day would normalize into the
// wrong month (Mar 31 − 1 month = Mar 3).
func lastMonths(n int) []string {
	t := time.Now()
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.Local)
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, first.AddDate(0, -i, 0).Format("2006-01"))
	}
	return out
}
