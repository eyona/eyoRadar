package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"eyoradar/internal/api"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// assignedAPI serves GET /api/assigned: the probes this master has assigned to
// the calling agent's site. The agent authenticates with the same bearer token
// the master uses to poll it; the master maps token → site and returns that
// site's deployable probes (cleaned of any credentials).
func (s *Server) assignedAPI(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	site, ok, err := s.st.AgentSiteByToken(token)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	names, err := s.st.AssignedMonitors(site)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	set := api.ProbeSet{Site: site}
	for _, name := range names {
		row, err := s.st.GetMonitor(name)
		if errors.Is(err, store.ErrNotFound) {
			continue // assigned probe was deleted; drop it from the set
		}
		if err != nil {
			// Not "deleted": a probe missing from the set is removed from the
			// agent, history included. Fail, and the agent keeps what it runs.
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if def, ok := cleanProbeForDeploy(row); ok {
			set.Probes = append(set.Probes, def)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(set)
}

// cleanProbeForDeploy prepares a probe to be run by an external agent: it must be
// a deployable type, and it is stripped of anything that must not cross the trust
// boundary (a mailbox/service password) and of node-local state (the enabled
// flag, managed on the agent side).
func cleanProbeForDeploy(row store.MonitorRow) (api.ProbeDef, bool) {
	if !config.IsDeployable(row.Type) {
		return api.ProbeDef{}, false
	}
	m, err := config.ParseMonitor([]byte(row.YAML))
	if err != nil {
		return api.ProbeDef{}, false
	}
	m.Password = "" // imap/pop: an external node does a banner/TLS check, no login
	m.Enabled = nil // the agent owns the enabled state of its managed probes
	m.Vitals = 0    // lab runs are the hub's (its external worker), never an agent's
	y, err := config.MarshalMonitor(m)
	if err != nil {
		return api.ProbeDef{}, false
	}
	return api.ProbeDef{Name: row.Name, Type: row.Type, Group: row.Group, YAML: string(y)}, true
}
