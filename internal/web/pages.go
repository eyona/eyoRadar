package web

import (
	"net/http"
	"regexp"
	"strings"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

var slugRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// --- view models ---

type statusPageData struct {
	Title       string
	Description string
	Nav         Nav
	PageTitle   string
	Services    []ServiceView
	Monitors    []MonitorView
	Pages       []store.StatusPage // all pages, for the public nav
	Current     string             // slug of the page being shown
}

type adminPagesData struct {
	Title string
	Nav   Nav
	Pages []store.StatusPage
	Error string
}

type adminPageEditData struct {
	Title     string
	Nav       Nav
	Slug      string
	PageTitle string
	Services  []string // services on the page, in order
	AvailSvc  []string // services not yet on the page
	Members   []string // monitors on the page, in order
	Available []string // monitors not yet on the page
	Error     string
}

// --- public status page ---

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request) {
	page, err := s.st.GetStatusPage(r.PathValue("slug"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderStatusPage(w, r, page)
}

// renderStatusPage renders one public status page, with a nav listing the other
// pages. Shared by /status/{slug} and the anonymous home.
func (s *Server) renderStatusPage(w http.ResponseWriter, r *http.Request, page store.StatusPage) {
	cfg := s.conf()
	d := statusPageData{
		Title:       page.Title + " — " + cfg.SiteTitle,
		Description: cfg.Description,
		Nav:         s.navFor(r),
		PageTitle:   page.Title,
		Current:     page.Slug,
	}
	if pages, err := s.st.ListStatusPages(); err == nil {
		d.Pages = pages
	}

	svcByName := map[string]config.Service{}
	for _, sv := range cfg.Services {
		svcByName[sv.Name] = sv
	}
	svcNames, err := s.st.PageServices(page.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, name := range svcNames {
		if sv, ok := svcByName[name]; ok { // skip services removed since being added
			d.Services = append(d.Services, s.serviceView(sv))
		}
	}

	monByName := map[string]config.Monitor{}
	for _, m := range cfg.Monitors {
		monByName[m.Name] = m
	}
	monNames, err := s.st.PageMonitors(page.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, name := range monNames {
		if m, ok := monByName[name]; ok {
			d.Monitors = append(d.Monitors, s.monitorView(m))
		}
	}
	// A near-expiry warning is operator business: on a public page the service
	// simply shows up — it IS up — and the condition stays on the
	// internal views and in the notifications.
	for i := range d.Services {
		if d.Services[i].Status == "warn" {
			d.Services[i].Status = "up"
		}
		for j := range d.Services[i].Members {
			if d.Services[i].Members[j].Status == "warn" {
				d.Services[i].Members[j].Status = "up"
			}
		}
	}
	// Check errors are operator business too: they carry the target's URL with
	// its query, internal addresses and ports, database errors. A public tick
	// says when and how fast, not why.
	for i := range d.Monitors {
		if d.Monitors[i].Status == "warn" {
			d.Monitors[i].Status = "up"
		}
		d.Monitors[i].Message = ""
		for j := range d.Monitors[i].Ticks {
			t := &d.Monitors[i].Ticks[j]
			if parts := strings.SplitN(t.Title, " · ", 3); len(parts) == 3 { // time · latency · message
				t.Title = parts[0] + " · " + parts[1]
			}
		}
	}
	s.render(w, s.statusTmpl, "layout", d)
}

// --- admin: pages list / create / delete ---

func (s *Server) adminPages(w http.ResponseWriter, r *http.Request) {
	s.renderPages(w, r, "")
}

func (s *Server) renderPages(w http.ResponseWriter, r *http.Request, errMsg string) {
	pages, err := s.st.ListStatusPages()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, s.pagesTmpl, "layout", adminPagesData{
		Title: "Status pages — " + s.conf().SiteTitle, Nav: s.navFor(r), Pages: pages, Error: errMsg,
	})
}

func (s *Server) adminPageCreate(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	title := r.PostFormValue("title")
	if !slugRe.MatchString(slug) {
		s.renderPages(w, r, "Slug must contain only lowercase letters, digits and hyphens.")
		return
	}
	if title == "" {
		title = slug
	}
	if err := s.st.CreateStatusPage(slug, title); err != nil {
		s.renderPages(w, r, "Could not create page (does the slug already exist?).")
		return
	}
	http.Redirect(w, r, "/admin/pages/edit/"+slug, http.StatusSeeOther)
}

func (s *Server) adminPageDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.DeleteStatusPage(r.PostFormValue("slug")); err != nil {
		s.renderPages(w, r, "Page not found.")
		return
	}
	http.Redirect(w, r, "/admin/pages", http.StatusSeeOther)
}

// adminPageSetDefault marks a page as the one shown to anonymous visitors on "/".
func (s *Server) adminPageSetDefault(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.SetDefaultPage(r.PostFormValue("slug")); err != nil {
		s.renderPages(w, r, "Page not found.")
		return
	}
	http.Redirect(w, r, "/admin/pages", http.StatusSeeOther)
}

// --- admin: edit page membership ---

func (s *Server) adminPageEdit(w http.ResponseWriter, r *http.Request) {
	s.renderPageEdit(w, r, r.PathValue("slug"), "")
}

func (s *Server) renderPageEdit(w http.ResponseWriter, r *http.Request, slug, errMsg string) {
	page, err := s.st.GetStatusPage(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	members, err := s.st.PageMonitors(page.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	inPage := map[string]bool{}
	for _, m := range members {
		inPage[m] = true
	}
	var available []string
	for _, m := range s.conf().Monitors {
		if !inPage[m.Name] {
			available = append(available, m.Name)
		}
	}

	pageSvcs, err := s.st.PageServices(page.ID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	svcInPage := map[string]bool{}
	for _, sv := range pageSvcs {
		svcInPage[sv] = true
	}
	var availSvc []string
	for _, sv := range s.conf().Services {
		if !svcInPage[sv.Name] {
			availSvc = append(availSvc, sv.Name)
		}
	}

	s.render(w, s.pageEditTmpl, "layout", adminPageEditData{
		Title: page.Title + " — " + s.conf().SiteTitle, Nav: s.navFor(r),
		Slug: page.Slug, PageTitle: page.Title,
		Services: pageSvcs, AvailSvc: availSvc, Members: members, Available: available, Error: errMsg,
	})
}

func (s *Server) adminPageAddMonitor(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	page, err := s.st.GetStatusPage(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.AddPageMonitor(page.ID, r.PostFormValue("monitor")); err != nil {
		s.renderPageEdit(w, r, slug, "Could not add monitor.")
		return
	}
	http.Redirect(w, r, "/admin/pages/edit/"+slug, http.StatusSeeOther)
}

func (s *Server) adminPageRemoveMonitor(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	page, err := s.st.GetStatusPage(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.RemovePageMonitor(page.ID, r.PostFormValue("monitor")); err != nil {
		s.renderPageEdit(w, r, slug, "Could not remove monitor.")
		return
	}
	http.Redirect(w, r, "/admin/pages/edit/"+slug, http.StatusSeeOther)
}

func (s *Server) adminPageAddService(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	page, err := s.st.GetStatusPage(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.AddPageService(page.ID, r.PostFormValue("service")); err != nil {
		s.renderPageEdit(w, r, slug, "Could not add service.")
		return
	}
	http.Redirect(w, r, "/admin/pages/edit/"+slug, http.StatusSeeOther)
}

func (s *Server) adminPageRemoveService(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	page, err := s.st.GetStatusPage(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.RemovePageService(page.ID, r.PostFormValue("service")); err != nil {
		s.renderPageEdit(w, r, slug, "Could not remove service.")
		return
	}
	http.Redirect(w, r, "/admin/pages/edit/"+slug, http.StatusSeeOther)
}
