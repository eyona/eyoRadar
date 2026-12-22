package web

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/store"
)

type option struct{ Key, Label string }

// The looks a module may take, the first one by default. Their styles are in
// static/embed.css.
var embedLooks = []option{
	{"panel", "Panel — a neutral card"},
	{"terminal", "Terminal — a monospace window"},
	{"minimal", "Minimal — lines only, no frame"},
	{"badge", "Badge — one line, for a footer"},
}

var embedColors = []option{{"dark", "Dark"}, {"light", "Light"}, {"auto", "Follow the visitor's system"}}
var embedLangs = []option{{"en", "English"}, {"fr", "Français"}}

const embedSpareRows = 3 // empty lines offered under the existing ones

var (
	accentRe    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	embedHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
)

type adminEmbedsData struct {
	Title  string
	Nav    Nav
	Embeds []store.Embed
	Error  string
}

type adminEmbedEditData struct {
	Title    string
	Nav      Nav
	E        store.Embed
	Origins  string
	Rows     []store.EmbedRow // the lines, then spare empty ones
	Services []string
	Probes   []string
	Looks    []option
	Colors   []option
	Langs    []option
	Base     string // this node's address, for the snippet
	Saved    bool
	Error    string
}

// parseOrigins reads the allowed sites, one per line. Each is an exact origin:
// a scheme and a host, no path and no wildcard. https only, but for localhost.
func parseOrigins(text string) ([]string, error) {
	var out []string
	for _, f := range strings.Fields(text) {
		u, err := url.Parse(strings.ToLower(f))
		if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" ||
			!embedHostRe.MatchString(u.Hostname()) {
			return nil, fmt.Errorf("%q is not a site address such as https://example.com", f)
		}
		if p := u.Port(); p != "" {
			if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("%q has an invalid port", f)
			}
		}
		local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
		if u.Scheme != "https" && !(u.Scheme == "http" && local) {
			return nil, fmt.Errorf("%q must use https", f)
		}
		if o := u.Scheme + "://" + u.Host; !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Server) adminEmbeds(w http.ResponseWriter, r *http.Request) { s.renderEmbeds(w, r, "") }

func (s *Server) renderEmbeds(w http.ResponseWriter, r *http.Request, errMsg string) {
	list, err := s.st.ListEmbeds()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, s.embedsTmpl, "layout", adminEmbedsData{Title: "Status modules — " + s.conf().SiteTitle, Nav: s.navFor(r), Embeds: list, Error: errMsg})
}

func (s *Server) adminEmbedCreate(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug, title := r.PostFormValue("slug"), strings.TrimSpace(r.PostFormValue("title"))
	if !slugRe.MatchString(slug) {
		s.renderEmbeds(w, r, "Slug must contain only lowercase letters, digits and hyphens.")
		return
	}
	if title == "" {
		title = slug
	}
	e := store.Embed{Slug: slug, Title: title, Look: embedLooks[0].Key, Colors: "dark", Lang: "en", ConfirmMin: 15, Uptime: true, Enabled: true}
	if err := s.st.CreateEmbed(e, time.Now()); err != nil {
		s.renderEmbeds(w, r, "Could not create the module (does the slug already exist?).")
		return
	}
	http.Redirect(w, r, "/admin/embeds/edit/"+slug, http.StatusSeeOther)
}

func (s *Server) adminEmbedDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	slug := r.PostFormValue("slug")
	if err := s.st.DeleteEmbed(slug); err != nil {
		s.renderEmbeds(w, r, "Module not found.")
		return
	}
	s.embeds.forget(slug)
	http.Redirect(w, r, "/admin/embeds", http.StatusSeeOther)
}

func (s *Server) adminEmbedEdit(w http.ResponseWriter, r *http.Request) {
	e, err := s.st.GetEmbed(r.PathValue("slug"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderEmbedEdit(w, r, e, strings.Join(e.Origins, "\n"), "")
}

func (s *Server) renderEmbedEdit(w http.ResponseWriter, r *http.Request, e store.Embed, origins, errMsg string) {
	cfg := s.conf()
	d := adminEmbedEditData{Title: e.Title + " — " + cfg.SiteTitle, Nav: s.navFor(r), E: e, Origins: origins,
		Rows: append(slices.Clone(e.Rows), make([]store.EmbedRow, embedSpareRows)...), Looks: embedLooks, Colors: embedColors, Langs: embedLangs,
		Base: strings.TrimRight(cfg.PublicURL, "/"), Saved: r.URL.Query().Get("saved") == "1", Error: errMsg}
	for _, sv := range cfg.Services {
		d.Services = append(d.Services, sv.Name)
	}
	for _, m := range cfg.Monitors {
		d.Probes = append(d.Probes, m.Name)
	}
	if d.Base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		d.Base = scheme + "://" + r.Host
	}
	s.render(w, s.embedEditTmpl, "layout", d)
}

// embedFromForm reads the editor. The module comes back as typed even with an
// error, so the form keeps the input.
func embedFromForm(f url.Values) (store.Embed, error) {
	e := store.Embed{Slug: f.Get("slug"), Title: strings.TrimSpace(f.Get("title")), Look: f.Get("look"), Colors: f.Get("colors"),
		Lang: f.Get("lang"), Accent: strings.TrimSpace(f.Get("accent")), Uptime: f.Get("uptime") == "1", Enabled: f.Get("enabled") == "1"}
	var errs []error
	labels, details, targets := f["label"], f["detail"], f["target"]
	for i := range labels {
		if i >= len(details) || i >= len(targets) {
			break
		}
		row := store.EmbedRow{Label: strings.TrimSpace(labels[i]), Detail: strings.TrimSpace(details[i]), Target: targets[i]}
		switch {
		case row == store.EmbedRow{}:
			continue
		case row.Label == "" || row.Target == "":
			errs = append(errs, errors.New("each line needs a label and what measures it"))
		}
		e.Rows = append(e.Rows, row)
	}
	var err error
	if e.Origins, err = parseOrigins(f.Get("origins")); err != nil {
		errs = append(errs, err)
	}
	has := func(opts []option, k string) bool {
		return slices.ContainsFunc(opts, func(o option) bool { return o.Key == k })
	}
	if !has(embedLooks, e.Look) || !has(embedColors, e.Colors) || !has(embedLangs, e.Lang) {
		errs = append(errs, errors.New("unknown look, colors or language"))
	}
	if e.Accent != "" && !accentRe.MatchString(e.Accent) {
		errs = append(errs, errors.New("the accent is a color such as #4ade80, or empty"))
	}
	if e.ConfirmMin, err = strconv.Atoi(f.Get("confirm_min")); err != nil || e.ConfirmMin < 0 || e.ConfirmMin > 120 {
		errs = append(errs, errors.New("the delay before an outage shows is 0 to 120 minutes"))
	}
	if len(errs) > 0 {
		return e, errs[0]
	}
	return e, nil
}

func (s *Server) adminEmbedSave(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	e, err := embedFromForm(r.PostForm)
	if err != nil {
		s.renderEmbedEdit(w, r, e, r.PostFormValue("origins"), "Not saved: "+err.Error()+".")
		return
	}
	if err := s.st.UpdateEmbed(e); errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.renderEmbedEdit(w, r, e, r.PostFormValue("origins"), "Could not save the module.")
		return
	}
	s.embeds.forget(e.Slug)
	http.Redirect(w, r, "/admin/embeds/edit/"+e.Slug+"?saved=1", http.StatusSeeOther)
}
