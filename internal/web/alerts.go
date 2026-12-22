package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type adminAlertsData struct {
	Title  string
	Nav    Nav
	Alerts []store.AlertRow
	Error  string
	Routes []routeView
	Route  store.AlertRouteRow // the route form: empty, being edited, or rejected
}

// routeView is one alert route row, with how many probes it currently covers
// (0 flags a selector that matches nothing — usually a typo).
type routeView struct {
	store.AlertRouteRow
	Probes int
}

type adminAlertFormData struct {
	Title   string
	Nav     Nav
	Alert   store.AlertRow
	IsNew   bool
	Error   string
	TestOK  bool
	TestMsg string
	alertHidden
}

// alertHidden is what the edit form holds back: a stored password or token,
// and URLs carrying a credential (telegram://TOKEN@…, https://api:KEY@gw…,
// ?token=…), shown masked as a placeholder. Their field is empty, and saving
// it empty keeps the stored value.
type alertHidden struct {
	SecretSet    bool
	URLHint      string // the masked URL, when it is held back
	FallbackHint string // the masked fallback gateways, when one is held back
}

// hideSecrets takes the secrets out of an alert about to be shown.
func hideSecrets(a *store.AlertRow) (h alertHidden) {
	h.SecretSet, a.Password = a.Password != "", ""
	if urlHasSecret(a.URL) {
		h.URLHint, a.URL = maskURL(a.URL), ""
	}
	for _, u := range a.FallbackURLs {
		if urlHasSecret(u) {
			masked := make([]string, len(a.FallbackURLs))
			for i, f := range a.FallbackURLs {
				masked[i] = maskURL(f)
			}
			h.FallbackHint, a.FallbackURLs = strings.Join(masked, ", "), nil
			break
		}
	}
	return h
}

// urlHasSecret: a URL with a user, a password or a query may carry a token.
func urlHasSecret(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.User != nil || u.RawQuery != "")
}

// alertRowFromForm parses the alert editor form into a store.AlertRow.
func alertRowFromForm(r *http.Request) store.AlertRow {
	r.ParseForm()
	if r.PostFormValue("type") == "slack" {
		return store.AlertRow{
			Name:       strings.TrimSpace(r.PostFormValue("name")),
			Type:       "slack",
			Password:   strings.TrimSpace(r.PostFormValue("slack_token")),
			Recipients: splitCSV(r.PostFormValue("slack_channels")),
		}
	}
	return store.AlertRow{
		Name:         strings.TrimSpace(r.PostFormValue("name")),
		Type:         r.PostFormValue("type"),
		URL:          strings.TrimSpace(r.PostFormValue("url")),
		Username:     strings.TrimSpace(r.PostFormValue("username")),
		Password:     r.PostFormValue("password"),
		Number:       strings.TrimSpace(r.PostFormValue("number")),
		Recipients:   splitCSV(r.PostFormValue("recipients")),
		FallbackURLs: splitCSV(r.PostFormValue("fallback_urls")),
	}
}

func (s *Server) adminAlerts(w http.ResponseWriter, r *http.Request) {
	var form store.AlertRouteRow
	if sel := r.URL.Query().Get("route"); sel != "" { // edit link: prefill the route form
		routes, _ := s.st.ListAlertRoutes()
		for _, rt := range routes {
			if rt.Selector == sel {
				form = rt
			}
		}
	}
	s.renderAlertsForm(w, r, "", form)
}

func (s *Server) renderAlerts(w http.ResponseWriter, r *http.Request, errMsg string) {
	s.renderAlertsForm(w, r, errMsg, store.AlertRouteRow{})
}

func (s *Server) renderAlertsForm(w http.ResponseWriter, r *http.Request, errMsg string, form store.AlertRouteRow) {
	alerts, err := s.st.ListAlerts()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	routes, err := s.st.ListAlertRoutes()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	cfg := s.conf()
	views := make([]routeView, len(routes))
	for i, rt := range routes {
		views[i].AlertRouteRow = rt
		for _, m := range cfg.Monitors {
			if got, ok := cfg.RouteFor(m.Category, m.Group); ok && got.Match == rt.Selector {
				views[i].Probes++
			}
		}
	}
	s.render(w, s.alertsTmpl, "layout", adminAlertsData{
		Title: "Alerts — " + cfg.SiteTitle, Nav: s.navFor(r), Alerts: alerts, Error: errMsg,
		Routes: views, Route: form,
	})
}

// adminAlertRouteSave creates or updates the route for a selector, after
// checking it against the live channels so a typo never reaches the reload.
func (s *Server) adminAlertRouteSave(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	rt := store.AlertRouteRow{
		Selector: strings.TrimSpace(r.PostFormValue("selector")),
		Alerts:   splitCSV(r.PostFormValue("alerts")),
		Replace:  r.PostFormValue("mode") == "replace",
	}
	sel, err := config.NormalizeMatch(rt.Selector)
	if err != nil {
		s.renderAlertsForm(w, r, "Route: "+err.Error(), rt)
		return
	}
	rt.Selector = sel
	if len(rt.Alerts) == 0 && !rt.Replace {
		s.renderAlertsForm(w, r, "Route "+sel+": pick at least one channel (to silence the group, choose replace with no channel).", rt)
		return
	}
	for _, a := range rt.Alerts {
		if _, ok := s.conf().Alerts[a]; !ok {
			s.renderAlertsForm(w, r, fmt.Sprintf("Route %s: unknown channel %q.", sel, a), rt)
			return
		}
	}
	if err := s.st.UpsertAlertRoute(rt); err != nil {
		s.renderAlertsForm(w, r, "Could not save the route.", rt)
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderAlerts(w, r, "Saved, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

func (s *Server) adminAlertRouteDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.DeleteAlertRoute(r.PostFormValue("selector")); err != nil {
		s.renderAlerts(w, r, "Route not found.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderAlerts(w, r, "Deleted, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

func (s *Server) adminAlertNew(w http.ResponseWriter, r *http.Request) {
	s.render(w, s.alertFormTmpl, "layout", adminAlertFormData{
		Title: "New alert — " + s.conf().SiteTitle, Nav: s.navFor(r), IsNew: true,
	})
}

func (s *Server) adminAlertEdit(w http.ResponseWriter, r *http.Request) {
	a, err := s.st.GetAlert(r.PathValue("name"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	hidden := hideSecrets(&a) // never sent back to the browser
	s.render(w, s.alertFormTmpl, "layout", adminAlertFormData{
		Title: a.Name + " — " + s.conf().SiteTitle, Nav: s.navFor(r), Alert: a, alertHidden: hidden,
	})
}

// postedAlert reads the alert form. An existing alert's secret left empty —
// password, token, or a URL holding a credential — is the stored one: the edit
// form never shows it. The second row is the one to render back, without the
// stored secrets, and hidden says which were held back.
func (s *Server) postedAlert(r *http.Request) (a, shown store.AlertRow, isNew bool, hidden alertHidden) {
	a = alertRowFromForm(r)
	isNew = r.PostFormValue("new") == "1"
	if !isNew {
		// "shoutrrr" (from a seeded file) and "" (the form's) are the same type
		if old, err := s.st.GetAlert(a.Name); err == nil && strings.TrimPrefix(old.Type, "shoutrrr") == a.Type {
			held := old
			h := hideSecrets(&held)
			if a.Password == "" && h.SecretSet {
				a.Password, hidden.SecretSet = old.Password, true
			}
			if a.URL == "" && h.URLHint != "" {
				a.URL, hidden.URLHint = old.URL, h.URLHint
			}
			if len(a.FallbackURLs) == 0 && h.FallbackHint != "" && r.PostFormValue("clear_fallbacks") == "" {
				a.FallbackURLs, hidden.FallbackHint = old.FallbackURLs, h.FallbackHint
			}
		}
	}
	shown = a
	if hidden.SecretSet {
		shown.Password = ""
	}
	if hidden.URLHint != "" {
		shown.URL = ""
	}
	if hidden.FallbackHint != "" {
		shown.FallbackURLs = nil
	}
	return a, shown, isNew, hidden
}

func (s *Server) adminAlertSave(w http.ResponseWriter, r *http.Request) {
	a, shown, isNew, hidden := s.postedAlert(r)
	fail := func(msg string) {
		s.render(w, s.alertFormTmpl, "layout", adminAlertFormData{
			Title: "Alert — " + s.conf().SiteTitle, Nav: s.navFor(r), Alert: shown, IsNew: isNew,
			alertHidden: hidden, Error: msg,
		})
	}
	if err := s.validateAlert(a); err != nil {
		fail(err.Error())
		return
	}
	if err := s.st.UpsertAlert(a); err != nil {
		fail("Could not save alert.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		fail("Saved, but applying live failed: " + err.Error())
		return
	}
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

// alertTarget is where an alert goes, for the alerts list: the channel, number
// or host — never a token. A shoutrrr URL often carries one (telegram://TOKEN@…,
// smtp://user:pass@…), so its userinfo and query are masked.
func alertTarget(a store.AlertRow) string {
	switch a.Type {
	case "slack":
		return "slack " + strings.Join(a.Recipients, ", ")
	case "freemobile":
		return a.Username
	case "signal":
		return a.Number + " → " + strings.Join(a.Recipients, ", ")
	}
	return maskURL(a.URL)
}

// maskURL is a URL without what may be a credential: its userinfo and query.
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "(invalid URL)"
	}
	t := u.Scheme + "://"
	if u.User != nil {
		t += "•••@"
	}
	t += u.Host + u.Path
	if u.RawQuery != "" {
		t += "?•••"
	}
	return t
}

// alertConfig converts a stored alert row to a config.Alert with ${VAR}
// references expanded (so a token entered in the admin UI works like a file one).
func alertConfig(a store.AlertRow) config.Alert {
	return config.Alert{
		Type: a.Type, URL: a.URL, User: a.Username, Pass: a.Password,
		Number: a.Number, Recipients: a.Recipients, FallbackURLs: a.FallbackURLs,
	}.Expanded()
}

// validateAlert checks required fields and that the notifier actually builds
// (e.g. a well-formed shoutrrr URL) before it is persisted.
func (s *Server) validateAlert(a store.AlertRow) error {
	if a.Name == "" {
		return errBadField("name is required")
	}
	_, err := alert.BuildNotifiers(map[string]config.Alert{a.Name: alertConfig(a)})
	return err
}

// adminAlertTest builds the notifier from the current form and sends a test
// message, reporting success or the exact delivery error (e.g. a gateway 400) —
// without saving, so you can iterate on the URL/token.
func (s *Server) adminAlertTest(w http.ResponseWriter, r *http.Request) {
	a, shown, isNew, hidden := s.postedAlert(r)
	render := func(d adminAlertFormData) {
		d.Title, d.Nav, d.Alert, d.IsNew = "Alert — "+s.conf().SiteTitle, s.navFor(r), shown, isNew
		d.alertHidden = hidden
		s.render(w, s.alertFormTmpl, "layout", d)
	}
	if a.Name == "" {
		render(adminAlertFormData{TestMsg: "Give the alert a name first."})
		return
	}
	ns, err := alert.BuildNotifiers(map[string]config.Alert{a.Name: alertConfig(a)})
	if err != nil {
		render(adminAlertFormData{TestMsg: "Cannot build notifier: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := ns[a.Name].Send(ctx, "[eyoRadar] test", "Test alert from "+s.conf().SiteTitle); err != nil {
		render(adminAlertFormData{TestMsg: "Delivery failed: " + err.Error()})
		return
	}
	render(adminAlertFormData{TestOK: true, TestMsg: "Test notification sent."})
}

func (s *Server) adminAlertDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := r.PostFormValue("name")
	if used := s.alertReferencedBy(name); used != "" {
		s.renderAlerts(w, r, fmt.Sprintf("Cannot delete %q: still used by %s.", name, used))
		return
	}
	if err := s.st.DeleteAlert(name); err != nil {
		s.renderAlerts(w, r, "Alert not found.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderAlerts(w, r, "Deleted, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/alerts", http.StatusSeeOther)
}

// alertReferencedBy returns a description of the defaults, the route or the
// first monitor that reference the named alert, or "" if none do.
func (s *Server) alertReferencedBy(name string) string {
	cfg := s.conf()
	for _, a := range cfg.Defaults.Alerts {
		if a == name {
			return "the defaults"
		}
	}
	for _, rt := range cfg.AlertRoutes { // before probes: they inherit it from here
		for _, a := range rt.Alerts {
			if a == name {
				return "the route " + rt.Match
			}
		}
	}
	for _, m := range cfg.Monitors {
		for _, a := range m.Alerts {
			if a == name {
				return "probe " + m.Name
			}
		}
	}
	return ""
}
