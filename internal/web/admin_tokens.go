package web

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"time"

	"eyoradar/internal/store"
)

// apiScopes are the scopes a token may carry, with what they allow.
var apiScopes = []struct{ Name, Desc string }{
	{"probes", "read, create and edit probe definitions (GET/PUT/PATCH /api/admin/probes)"},
	{"vitals", "lab worker: read the pages to measure, report their Core Web Vitals (GET /api/vitals/targets, POST /api/vitals/results)"},
}

type adminTokensData struct {
	Title   string
	Nav     Nav
	Error   string
	Tokens  []store.APIToken
	Scopes  []struct{ Name, Desc string }
	Created string // the new token's secret, shown this once
	NewName string
}

var tokenNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func (s *Server) adminTokens(w http.ResponseWriter, r *http.Request) {
	s.renderTokens(w, r, adminTokensData{})
}

func (s *Server) renderTokens(w http.ResponseWriter, r *http.Request, d adminTokensData) {
	toks, err := s.st.ListAPITokens()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	d.Title, d.Nav, d.Tokens, d.Scopes = "API tokens — "+s.conf().SiteTitle, s.navFor(r), toks, apiScopes
	w.Header().Set("Cache-Control", "no-store") // the page may carry a fresh secret
	s.render(w, s.tokensTmpl, "layout", d)
}

// adminTokenCreate mints a token: 32 random bytes, shown once, stored hashed.
func (s *Server) adminTokenCreate(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !tokenNameRE.MatchString(name) {
		s.renderTokens(w, r, adminTokensData{Error: "Name: letters, digits, dot, dash or underscore (e.g. claude, ci-globex)."})
		return
	}
	var scopes []string
	for _, sc := range apiScopes {
		if r.PostFormValue("scope_"+sc.Name) == "1" {
			scopes = append(scopes, sc.Name)
		}
	}
	if len(scopes) == 0 {
		s.renderTokens(w, r, adminTokensData{Error: "Pick at least one scope."})
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	secret := "eyr_" + base64.RawURLEncoding.EncodeToString(raw)
	if err := s.st.CreateAPIToken(name, secret, scopes, currentUser(r).Username, time.Now()); err != nil {
		s.renderTokens(w, r, adminTokensData{Error: "A token named " + name + " already exists: revoke it first, or pick another name."})
		return
	}
	s.renderTokens(w, r, adminTokensData{Created: secret, NewName: name})
}

func (s *Server) adminTokenDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.st.DeleteAPIToken(r.PostFormValue("name")); err != nil {
		s.renderTokens(w, r, adminTokensData{Error: "Token not found."})
		return
	}
	http.Redirect(w, r, "/admin/tokens", http.StatusSeeOther)
}
