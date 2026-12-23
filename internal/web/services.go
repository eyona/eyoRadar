package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type adminServicesData struct {
	Title    string
	Nav      Nav
	Services []store.Service
	Error    string
}

type adminServiceEditData struct {
	Title     string
	Nav       Nav
	Name      string
	SvcTitle  string
	Members   []store.Target
	Available []store.Target // (site, monitor) pairs seen in results, not yet members
	Error     string
}

// serviceDetail builds a detail page for a service: the consolidated status plus
// one history section per member (node) — its uptime, latency sparkline and
// recent checks measured from that node.
func (s *Server) serviceDetail(name string, win chartWindow) (detailData, bool) {
	cfg := s.conf()
	var svc *config.Service
	for i := range cfg.Services {
		if cfg.Services[i].Name == name {
			svc = &cfg.Services[i]
			break
		}
	}
	if svc == nil {
		return detailData{}, false
	}
	title := svc.Title
	if title == "" {
		title = svc.Name
	}
	d := detailData{Title: title + " — " + cfg.SiteTitle, Name: svc.Name, Type: "service", MultiSite: true}
	statuses := make([]string, 0, len(svc.Members))
	for _, m := range svc.Members {
		sd := s.siteDetail(s.siteInfoFor(m.Site), m.Monitor, win)
		if m.Monitor != svc.Name { // explicit service with differing names: disambiguate
			sd.Site = m.Site + " · " + m.Monitor
		}
		statuses = append(statuses, sd.Status)
		d.Sites = append(d.Sites, sd)
		// A service's members watch the same target from several nodes, so the
		// first member that resolves to a local http probe gives the URL to show.
		if d.URL == "" {
			d.URL = s.probeURL(m.Monitor)
		}
	}
	d.Status = s.consolidate(statuses)
	d.Service = s.consolidatedUptime(svc.Members, d.Status)
	// The drift threshold is a probe's: shown when the members are one probe
	// seen from several nodes (the usual case), not for a mixed service.
	if names := memberNames(svc.Members); len(names) == 1 {
		d.Drift = s.driftView(names[0])
		d.Vitals = s.vitalsView(names[0], win)
		d.Maint = s.maintView(names[0], win)
	}
	d.Back = "/service/" + url.PathEscape(svc.Name)
	s.finishDetail(&d, win)
	return d, true
}

func memberNames(members []config.ServiceMember) []string {
	var out []string
	for _, m := range members {
		if !slices.Contains(out, m.Monitor) {
			out = append(out, m.Monitor)
		}
	}
	return out
}

// consolidatedUptime builds the service-level availability row: the same
// consolidation policy as the badge, applied hour by hour over each window, so
// a single node's blip no longer reads as service downtime.
func (s *Server) consolidatedUptime(members []config.ServiceMember, status string) *ServiceUptime {
	policy := s.conf().Consolidation // applyDefaults guarantees it is set and valid
	targets := make([]store.Target, 0, len(members))
	for _, m := range members {
		targets = append(targets, store.Target{Site: m.Site, Monitor: m.Monitor})
	}
	su := &ServiceUptime{Policy: policy, Status: status, Uptime24h: "—", Uptime30d: "—", Uptime1y: "—"}
	// The three windows nest, so one rollup scan (bounded by the 1y cutoff, and
	// anchored on a single now) serves them all.
	now := time.Now()
	dsts := []*string{&su.Uptime24h, &su.Uptime30d, &su.Uptime1y}
	sinces := []time.Time{now.Add(-24 * time.Hour), now.Add(-30 * 24 * time.Hour), now.Add(-365 * 24 * time.Hour)}
	ratios, hours, err := s.st.ConsolidatedUptimes(targets, sinces, policy)
	if err != nil {
		slog.Error("consolidated uptime", "error", err)
		return su
	}
	for i, dst := range dsts {
		if hours[i] > 0 {
			*dst = fmt.Sprintf("%.2f%%", ratios[i]*100)
		}
	}
	return su
}

func (s *Server) servicePage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !requestScope(r).service(s.conf(), name) {
		http.NotFound(w, r)
		return
	}
	d, ok := s.serviceDetail(name, parseWindow(r))
	if !ok {
		http.NotFound(w, r)
		return
	}
	d.Nav = s.navFor(r)
	s.render(w, s.svcDetailTmpl, "layout", d)
}

func (s *Server) serviceFragment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !requestScope(r).service(s.conf(), name) {
		http.NotFound(w, r)
		return
	}
	d, ok := s.serviceDetail(name, parseWindow(r))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.renderFragment(w, r, s.svcDetailTmpl, "detail_fragment", d)
}

func (s *Server) adminServices(w http.ResponseWriter, r *http.Request) {
	s.renderServices(w, r, "")
}

func (s *Server) renderServices(w http.ResponseWriter, r *http.Request, errMsg string) {
	services, err := s.st.ListServices()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, s.servicesTmpl, "layout", adminServicesData{
		Title: "Services — " + s.conf().SiteTitle, Nav: s.navFor(r), Services: services, Error: errMsg,
	})
}

func (s *Server) adminServiceCreate(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := strings.TrimSpace(r.PostFormValue("name"))
	title := strings.TrimSpace(r.PostFormValue("title"))
	if !slugRe.MatchString(name) {
		s.renderServices(w, r, "Name must contain only lowercase letters, digits and hyphens.")
		return
	}
	if err := s.st.CreateService(name, title); err != nil {
		s.renderServices(w, r, "Could not create service (does the name already exist?).")
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderServices(w, r, "Created, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/services/edit/"+name, http.StatusSeeOther)
}

func (s *Server) adminServiceDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.DeleteService(r.PostFormValue("name")); err != nil {
		s.renderServices(w, r, "Service not found.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderServices(w, r, "Deleted, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/services", http.StatusSeeOther)
}

func (s *Server) adminServiceEdit(w http.ResponseWriter, r *http.Request) {
	s.renderServiceEdit(w, r, r.PathValue("name"), "")
}

func (s *Server) renderServiceEdit(w http.ResponseWriter, r *http.Request, name, errMsg string) {
	svc, err := s.st.GetService(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	members, err := s.st.ServiceMembers(svc.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	isMember := map[store.Target]bool{}
	for _, m := range members {
		isMember[m] = true
	}
	targets, err := s.st.ResultTargets()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var available []store.Target
	for _, t := range targets {
		if !isMember[t] {
			available = append(available, t)
		}
	}
	s.render(w, s.serviceEditTmpl, "layout", adminServiceEditData{
		Title: svc.Name + " — " + s.conf().SiteTitle, Nav: s.navFor(r),
		Name: svc.Name, SvcTitle: svc.Title, Members: members, Available: available, Error: errMsg,
	})
}

func (s *Server) adminServiceAddMember(w http.ResponseWriter, r *http.Request) {
	name, site, monitor, ok := s.serviceMemberForm(w, r)
	if !ok {
		return
	}
	svc, err := s.st.GetService(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.AddServiceMember(svc.ID, site, monitor); err != nil {
		s.renderServiceEdit(w, r, name, "Could not add member.")
		return
	}
	s.reloadAndRedirect(w, r, "/admin/services/edit/"+name)
}

func (s *Server) adminServiceRemoveMember(w http.ResponseWriter, r *http.Request) {
	name, site, monitor, ok := s.serviceMemberForm(w, r)
	if !ok {
		return
	}
	svc, err := s.st.GetService(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.RemoveServiceMember(svc.ID, site, monitor); err != nil {
		s.renderServiceEdit(w, r, name, "Could not remove member.")
		return
	}
	s.reloadAndRedirect(w, r, "/admin/services/edit/"+name)
}

// serviceMemberForm parses the shared (name, target="site|monitor") form.
func (s *Server) serviceMemberForm(w http.ResponseWriter, r *http.Request) (name, site, monitor string, ok bool) {
	r.ParseForm()
	name = r.PostFormValue("name")
	site, monitor, found := strings.Cut(r.PostFormValue("target"), "|")
	if name == "" || !found || site == "" || monitor == "" {
		s.renderServiceEdit(w, r, name, "Pick a probe to add.")
		return "", "", "", false
	}
	return name, site, monitor, true
}

func (s *Server) reloadAndRedirect(w http.ResponseWriter, r *http.Request, to string) {
	if err := s.probes.Reload(); err != nil {
		http.Error(w, "applying live failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
