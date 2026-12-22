package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"eyoradar/internal/store"
)

// The admin API lets an automation (a CI, an operator's script, an assistant)
// manage probes with a named bearer token instead of a browser session. A
// token carries scopes; "probes" reads and writes probe definitions through
// the very path the admin form uses — the same validation, applied live, and
// a changed URL or cache_bust restarts its web-performance observation. Every
// call is logged with the token's name.

// apiError writes a JSON error body.
func apiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func apiJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// apiToken guards an admin API handler: a valid bearer token with the scope.
func (s *Server) apiToken(scope string, h func(http.ResponseWriter, *http.Request, store.APIToken)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		tok, found, err := s.st.APITokenBySecret(strings.TrimSpace(secret), time.Now())
		switch {
		case err != nil:
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		case !ok || !found:
			w.Header().Set("WWW-Authenticate", "Bearer")
			apiError(w, http.StatusUnauthorized, "a valid admin API token is required (Authorization: Bearer <token>)")
			return
		case !tok.Has(scope):
			apiError(w, http.StatusForbidden, fmt.Sprintf("token %q lacks the %q scope", tok.Name, scope))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
		h(w, r, tok)
	}
}

// apiProbe is a probe as the API returns it: its YAML document, as stored,
// and whether it runs.
type apiProbe struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	YAML    string `json:"yaml"`
}

func (s *Server) apiProbes(w http.ResponseWriter, r *http.Request, _ store.APIToken) {
	rows, err := s.st.ListMonitors()
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]apiProbe, 0, len(rows))
	for _, m := range rows {
		out = append(out, apiProbe{Name: m.Name, Enabled: m.Enabled, YAML: m.YAML})
	}
	apiJSON(w, out)
}

func (s *Server) apiProbeGet(w http.ResponseWriter, r *http.Request, _ store.APIToken) {
	name := r.PathValue("name")
	y, enabled, ok := s.probes.Raw(name)
	if !ok {
		apiError(w, http.StatusNotFound, "no probe named "+name)
		return
	}
	apiJSON(w, apiProbe{Name: name, Enabled: enabled, YAML: y})
}

// apiProbePut creates or replaces a probe from a full YAML document. The
// document's name must be the one in the path: a rename is a deliberate act,
// done from the admin form.
func (s *Server) apiProbePut(w http.ResponseWriter, r *http.Request, tok store.APIToken) {
	name := r.PathValue("name")
	var body struct {
		YAML string `json:"yaml"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.YAML) == "" {
		apiError(w, http.StatusBadRequest, `expected {"yaml": "<probe document>"}`)
		return
	}
	var head struct {
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal([]byte(body.YAML), &head); err != nil || head.Name != name {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("the document's name must be %q", name))
		return
	}
	_, _, exists := s.probes.Raw(name)
	s.applyFromAPI(w, r, tok, name, body.YAML, exists)
}

// apiProbePatch sets (or, with null, removes) top-level fields of a probe's
// YAML, leaving the rest of the document — order, comments — as it was:
// {"set": {"cache_bust": true, "url": "https://example.org/fr"}}.
func (s *Server) apiProbePatch(w http.ResponseWriter, r *http.Request, tok store.APIToken) {
	name := r.PathValue("name")
	var body struct {
		Set map[string]any `json:"set"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Set) == 0 {
		apiError(w, http.StatusBadRequest, `expected {"set": {"<field>": <value or null>, …}}`)
		return
	}
	if _, ok := body.Set["name"]; ok {
		apiError(w, http.StatusBadRequest, "renaming is not a patch: use the admin form")
		return
	}
	y, _, ok := s.probes.Raw(name)
	if !ok {
		apiError(w, http.StatusNotFound, "no probe named "+name)
		return
	}
	patched, err := patchYAML(y, body.Set)
	if err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.applyFromAPI(w, r, tok, name, patched, true)
}

// applyFromAPI applies a probe document through the admin path and answers
// with the stored result, or the validation error untouched.
func (s *Server) applyFromAPI(w http.ResponseWriter, r *http.Request, tok store.APIToken, name, doc string, exists bool) {
	renameFrom := ""
	if exists {
		renameFrom = name
	}
	if err := s.probes.Apply(doc, renameFrom); err != nil {
		slog.Warn("admin api: rejected", "token", tok.Name, "method", r.Method, "probe", name, "error", err)
		apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	slog.Info("admin api: probe applied", "token", tok.Name, "method", r.Method, "probe", name, "created", !exists)
	y, enabled, _ := s.probes.Raw(name)
	if !exists {
		w.WriteHeader(http.StatusCreated)
	}
	apiJSON(w, apiProbe{Name: name, Enabled: enabled, YAML: y})
}

// patchYAML sets or removes top-level keys of a YAML mapping document,
// keeping every other line as written.
func patchYAML(doc string, set map[string]any) (string, error) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &root); err != nil {
		return "", fmt.Errorf("stored definition does not parse: %w", err)
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("stored definition is not a YAML mapping")
	}
	m := root.Content[0]
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys) // new fields land in a stable order
	for _, key := range keys {
		val := set[key]
		idx := -1
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				idx = i
				break
			}
		}
		if val == nil {
			if idx >= 0 {
				m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
			}
			continue
		}
		var vn yaml.Node
		if err := vn.Encode(val); err != nil {
			return "", fmt.Errorf("%s: %w", key, err)
		}
		if idx >= 0 {
			m.Content[idx+1] = &vn
		} else {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &vn)
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return "", err
	}
	return buf.String(), nil
}
