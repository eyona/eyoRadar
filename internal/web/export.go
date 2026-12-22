package web

import (
	"net/http"

	"eyoradar/internal/export"
)

// adminExport downloads a snapshot of this node's managed configuration.
// scope=full is a backup (settings, alerts, agents, probes, services, status
// pages); scope=probes is just the probe definitions, to bring up another node
// with a ready-made probe set. Node identity is never included.
func (s *Server) adminExport(w http.ResponseWriter, r *http.Request) {
	scope, err := export.ParseScope(r.URL.Query().Get("scope"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	doc, err := export.Snapshot(s.st, scope)
	if err != nil {
		http.Error(w, "could not build the snapshot", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="eyoradar-`+string(scope)+`.yaml"`)
	w.Write(doc)
}
