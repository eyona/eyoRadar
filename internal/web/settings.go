package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type adminSettingsData struct {
	Title    string
	Nav      Nav
	Settings store.Settings
	Error    string
	Saved    bool
}

func (s *Server) adminSettings(w http.ResponseWriter, r *http.Request) {
	set, _, err := s.st.GetSettings()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.renderSettings(w, r, set, "", r.URL.Query().Get("saved") == "1")
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, set store.Settings, errMsg string, saved bool) {
	s.render(w, s.settingsTmpl, "layout", adminSettingsData{
		Title: "Settings — " + s.conf().SiteTitle, Nav: s.navFor(r), Settings: set, Error: errMsg, Saved: saved,
	})
}

func (s *Server) adminSettingsSave(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	set := store.Settings{
		SiteTitle:          strings.TrimSpace(r.PostFormValue("site_title")),
		Description:        strings.TrimSpace(r.PostFormValue("description")),
		Consolidation:      r.PostFormValue("consolidation"),
		DefaultInterval:    strings.TrimSpace(r.PostFormValue("default_interval")),
		DefaultTimeout:     strings.TrimSpace(r.PostFormValue("default_timeout")),
		DefaultRealert:     strings.TrimSpace(r.PostFormValue("default_realert")),
		DefaultAlerts:      splitCSV(r.PostFormValue("default_alerts")),
		AutoServiceByName:  r.PostFormValue("auto_service_by_name") != "",
		ResultsRetention:   strings.TrimSpace(r.PostFormValue("results_retention")),
		IncidentsRetention: strings.TrimSpace(r.PostFormValue("incidents_retention")),
		SuccessRetention:   strings.TrimSpace(r.PostFormValue("success_retention")),
	}
	set.DefaultFailureThreshold, _ = strconv.Atoi(strings.TrimSpace(r.PostFormValue("default_failure_threshold")))
	set.DefaultRetries, _ = strconv.Atoi(strings.TrimSpace(r.PostFormValue("default_retries")))

	if err := validateSettings(set); err != nil {
		s.renderSettings(w, r, set, err.Error(), false)
		return
	}
	if err := s.st.SaveSettings(set); err != nil {
		s.renderSettings(w, r, set, "Could not save settings.", false)
		return
	}
	if err := s.probes.Reload(); err != nil {
		// Persisted but the live reload failed — surface it rather than hide it.
		s.renderSettings(w, r, set, "Saved, but applying live failed: "+err.Error(), false)
		return
	}
	http.Redirect(w, r, "/admin/settings?saved=1", http.StatusSeeOther)
}

func validateSettings(set store.Settings) error {
	switch set.Consolidation {
	case "all-up", "any-up", "quorum":
	default:
		return errBadField("consolidation must be all-up, any-up or quorum")
	}
	for label, v := range map[string]string{
		"default interval": set.DefaultInterval, "default timeout": set.DefaultTimeout,
		"default realert":   set.DefaultRealert,
		"results retention": set.ResultsRetention, "incidents retention": set.IncidentsRetention,
		"success retention": set.SuccessRetention,
	} {
		if _, err := config.ParseDuration(v); err != nil {
			return errBadField("invalid " + label + " (use e.g. 30s, 5m, 1h; a year is 8760h)")
		}
	}
	if set.DefaultFailureThreshold < 1 {
		return errBadField("default failure threshold must be at least 1")
	}
	if set.DefaultRetries < 0 || set.DefaultRetries > config.MaxRetries {
		return errBadField(fmt.Sprintf("default retries must be between 0 and %d", config.MaxRetries))
	}
	return nil
}

type errBadField string

func (e errBadField) Error() string { return string(e) }

// splitCSV parses a comma-separated list, trimming spaces and dropping empties.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
