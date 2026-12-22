package web

import (
	"errors"
	"net/http"
	"strings"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

type adminAgentsData struct {
	Title  string
	Nav    Nav
	Agents []store.AgentRow
	Self   string // this node's own site (cannot be an agent)
	Error  string
}

type adminAgentFormData struct {
	Title string
	Nav   Nav
	Agent store.AgentRow
	From  string // the agent's current name, when editing: a different Site renames it
	IsNew bool
	Error string
	// TokenSet: the agent's token is stored but never shown; the field is
	// empty, and saving it empty keeps it.
	TokenSet bool
}

func (s *Server) adminAgents(w http.ResponseWriter, r *http.Request) {
	s.renderAgents(w, r, "")
}

func (s *Server) renderAgents(w http.ResponseWriter, r *http.Request, errMsg string) {
	agents, err := s.st.ListAgents()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, s.agentsTmpl, "layout", adminAgentsData{
		Title: "Agents — " + s.conf().SiteTitle, Nav: s.navFor(r), Agents: agents, Self: s.conf().Site, Error: errMsg,
	})
}

func (s *Server) adminAgentNew(w http.ResponseWriter, r *http.Request) {
	s.render(w, s.agentFormTmpl, "layout", adminAgentFormData{
		Title: "New agent — " + s.conf().SiteTitle, Nav: s.navFor(r), IsNew: true,
	})
}

func (s *Server) adminAgentEdit(w http.ResponseWriter, r *http.Request) {
	a, err := s.st.GetAgent(r.PathValue("site"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	tokenSet := a.Token != ""
	a.Token = ""
	s.render(w, s.agentFormTmpl, "layout", adminAgentFormData{
		Title: a.Site + " — " + s.conf().SiteTitle, Nav: s.navFor(r), Agent: a, From: a.Site, TokenSet: tokenSet,
	})
}

func (s *Server) adminAgentSave(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	a := store.AgentRow{
		Site:         strings.TrimSpace(r.PostFormValue("site")),
		URL:          strings.TrimSpace(r.PostFormValue("url")),
		Token:        strings.TrimSpace(r.PostFormValue("token")),
		PollInterval: strings.TrimSpace(r.PostFormValue("poll_interval")),
		StaleAfter:   strings.TrimSpace(r.PostFormValue("stale_after")),
	}
	isNew := r.PostFormValue("new") == "1"
	from := strings.TrimSpace(r.PostFormValue("from"))
	tokenSet := false
	if a.Token == "" && !isNew && from != "" {
		if old, err := s.st.GetAgent(from); err == nil && old.Token != "" {
			a.Token, tokenSet = old.Token, true
		}
	}
	reRender := func(msg string) {
		shown := a
		if tokenSet {
			shown.Token = ""
		}
		s.render(w, s.agentFormTmpl, "layout", adminAgentFormData{
			Title: "Agent — " + s.conf().SiteTitle, Nav: s.navFor(r), Agent: shown, From: from, IsNew: isNew,
			Error: msg, TokenSet: tokenSet,
		})
	}
	if err := s.validateAgent(a); err != nil {
		reRender(err.Error())
		return
	}
	// A new name renames the agent and carries its history along.
	if !isNew && from != "" && from != a.Site {
		switch err := s.st.RenameSite(from, a.Site); {
		case errors.Is(err, store.ErrConflict):
			reRender("A node named " + a.Site + " already exists, or has history under that name.")
			return
		case err != nil:
			reRender("Could not rename the agent.")
			return
		}
		from = a.Site
	}
	if err := s.st.UpsertAgent(a); err != nil {
		reRender("Could not save agent.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		reRender("Saved, but applying live failed: " + err.Error())
		return
	}
	http.Redirect(w, r, "/admin/agents", http.StatusSeeOther)
}

func (s *Server) validateAgent(a store.AgentRow) error {
	if s.conf().Role == "agent" {
		return errBadField("this node runs as an agent; only a hub polls agents")
	}
	if a.Site == "" || a.URL == "" || a.Token == "" {
		return errBadField("site, url and token are required")
	}
	if a.Site == s.conf().Site {
		return errBadField("an agent's site must differ from this node's own site")
	}
	for label, v := range map[string]string{"poll interval": a.PollInterval, "stale after": a.StaleAfter} {
		if _, err := config.ParseDuration(v); err != nil {
			return errBadField("invalid " + label + " (use e.g. 30s, 5m)")
		}
	}
	return nil
}

func (s *Server) adminAgentDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.DeleteAgent(r.PostFormValue("site")); err != nil {
		s.renderAgents(w, r, "Agent not found.")
		return
	}
	if err := s.probes.Reload(); err != nil {
		s.renderAgents(w, r, "Deleted, but applying live failed: "+err.Error())
		return
	}
	http.Redirect(w, r, "/admin/agents", http.StatusSeeOther)
}
