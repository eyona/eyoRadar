package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
)

func apiCall(srv *Server, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAdminAPIProbes(t *testing.T) {
	probes := newFakeProbes()
	probes.yaml["museum"] = "name: museum\ntype: http\n# the public site\nurl: https://www.museum.example/\ntimings: 15m\ngroup: Globex\n"
	probes.yaml["mx"] = "name: mx\ntype: ping\nhost: mx.example.org\n"
	srv, st := adminServer(t, probes)
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// The admin mints a token; the page shows it once.
	body := do(srv, "POST", "/admin/tokens/create", url.Values{"name": {"claude"}, "scope_probes": {"1"}}, ac).Body.String()
	token := regexp.MustCompile(`eyr_[A-Za-z0-9_-]{43}`).FindString(body)
	if token == "" {
		t.Fatal("the new token should be shown once")
	}
	if strings.Contains(do(srv, "GET", "/admin/tokens", nil, ac).Body.String(), token) {
		t.Error("the token must never be shown again")
	}

	// No token, a wrong one: 401.
	if rec := apiCall(srv, "GET", "/api/admin/probes", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token = %d", rec.Code)
	}
	if rec := apiCall(srv, "GET", "/api/admin/probes", "eyr_nope", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d", rec.Code)
	}

	// The list reads the stored definitions.
	st.UpsertMonitor("museum", "http", "Globex", probes.yaml["museum"])
	var list []apiProbe
	json.NewDecoder(apiCall(srv, "GET", "/api/admin/probes", token, "").Body).Decode(&list)
	if len(list) != 1 || list[0].Name != "museum" || !list[0].Enabled || !strings.Contains(list[0].YAML, "timings: 15m") {
		t.Errorf("list = %+v", list)
	}
	if rec := apiCall(srv, "GET", "/api/admin/probes/museum", token, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "timings: 15m") {
		t.Errorf("get = %d %s", rec.Code, rec.Body.String())
	}

	// PATCH: set cache_bust and the final URL; the rest of the document —
	// comment and order included — is untouched.
	rec := apiCall(srv, "PATCH", "/api/admin/probes/museum", token, `{"set": {"cache_bust": true, "url": "https://www.museum.example/fr"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d %s", rec.Code, rec.Body.String())
	}
	got := probes.yaml["museum"]
	for _, want := range []string{"# the public site", "url: https://www.museum.example/fr", "cache_bust: true", "timings: 15m", "group: Globex"} {
		if !strings.Contains(got, want) {
			t.Errorf("patched document lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "url:") > strings.Index(got, "timings:") {
		t.Errorf("url should keep its place:\n%s", got)
	}

	// The admin form's validation applies: cache_bust without timings is refused,
	// and nothing is stored.
	rec = apiCall(srv, "PATCH", "/api/admin/probes/mx", token, `{"set": {"cache_bust": true}}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "cache_bust") {
		t.Errorf("invalid patch = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(probes.yaml["mx"], "cache_bust") {
		t.Error("a refused patch must not be stored")
	}
	// null removes a field.
	apiCall(srv, "PATCH", "/api/admin/probes/museum", token, `{"set": {"cache_bust": null}}`)
	if strings.Contains(probes.yaml["museum"], "cache_bust") {
		t.Error("null should remove the field")
	}
	// No rename through a patch, no unknown probe.
	if rec := apiCall(srv, "PATCH", "/api/admin/probes/museum", token, `{"set": {"name": "x"}}`); rec.Code != http.StatusBadRequest {
		t.Errorf("rename by patch = %d", rec.Code)
	}
	if rec := apiCall(srv, "PATCH", "/api/admin/probes/nope", token, `{"set": {"url": "x"}}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown probe = %d", rec.Code)
	}

	// PUT creates (201) and needs the path's name in the document.
	if rec := apiCall(srv, "PUT", "/api/admin/probes/new", token, `{"yaml": "name: other\ntype: ping\nhost: h\n"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("name mismatch = %d", rec.Code)
	}
	if rec := apiCall(srv, "PUT", "/api/admin/probes/new", token, `{"yaml": "name: new\ntype: ping\nhost: h\n"}`); rec.Code != http.StatusCreated {
		t.Errorf("create = %d %s", rec.Code, rec.Body.String())
	}

	// Revoked: refused at once.
	do(srv, "POST", "/admin/tokens/delete", url.Values{"name": {"claude"}}, ac)
	if rec := apiCall(srv, "GET", "/api/admin/probes/museum", token, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked token = %d", rec.Code)
	}
}

func TestAdminTokenNeedsAScopeAndAName(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")
	for _, form := range []url.Values{{"name": {"x"}}, {"name": {"bad name!"}, "scope_probes": {"1"}}} {
		if body := do(srv, "POST", "/admin/tokens/create", form, ac).Body.String(); !strings.Contains(body, "login-error") {
			t.Errorf("form %v should be refused", form)
		}
	}
	if toks, _ := st.ListAPITokens(); len(toks) != 0 {
		t.Errorf("a refused form created a token: %+v", toks)
	}
}

// TestPatchYAMLKeepsTheDocument: quoting, order and untouched values of a
// stored definition (as the seed writes them) survive a patch.
func TestPatchYAMLKeepsTheDocument(t *testing.T) {
	doc := "name: \"museum\"\ntype: \"http\"\nurl: \"https://www.museum.example/\"\nexpect_status: 200\ngroup: \"Globex\"\ntimings: \"15m0s\"\n"
	got, err := patchYAML(doc, map[string]any{"cache_bust": true, "retries": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	want := "name: \"museum\"\ntype: \"http\"\nurl: \"https://www.museum.example/\"\nexpect_status: 200\ngroup: \"Globex\"\ntimings: \"15m0s\"\ncache_bust: true\nretries: 2\n"
	if got != want {
		t.Errorf("patched =\n%s\nwant\n%s", got, want)
	}
}
