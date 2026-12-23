package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"eyoradar/internal/auth"
	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// --- view models ---

type adminHomeData struct {
	Title string
	Nav   Nav
}

type adminUsersData struct {
	Title string
	Nav   Nav
	Users []store.User
	Error string
}

type probeRow struct {
	Name     string
	Type     string
	Category string // dashboard tab label ("Internal" when none)
	Group    string
	Enabled  bool
}

type adminProbesData struct {
	Title  string
	Nav    Nav
	Probes []probeRow
	Error  string
}

type adminProbeFormData struct {
	Title      string
	Nav        Nav
	Name       string
	YAML       string
	IsNew      bool
	Error      string
	Templates  []probeTemplate
	Deployable bool            // current type may be pushed to agents
	AgentSites []string        // configured agents this probe can be deployed to
	Deployed   map[string]bool // sites this probe is currently deployed to
}

// deployFields fills the "deploy to external nodes" part of the probe form: the
// agent sites, whether the type is deployable, and where it is already deployed.
func (s *Server) deployFields(name, yamlText string) (bool, []string, map[string]bool) {
	var sites []string
	for _, a := range s.conf().Agents {
		sites = append(sites, a.Site)
	}
	typ := ""
	if m, err := config.ParseMonitor([]byte(yamlText)); err == nil {
		typ = m.Type
	}
	deployed := map[string]bool{}
	if name != "" {
		if got, err := s.st.ProbeDeploymentSites(name); err == nil {
			for _, site := range got {
				deployed[site] = true
			}
		}
	}
	return config.IsDeployable(typ), sites, deployed
}

// probeTemplate is a starter YAML for one monitor type, offered as a button in
// the probe editor.
type probeTemplate struct {
	Type string
	YAML string
}

// probeTemplates seeds the type menu, in display order. Clicking a button loads
// the corresponding skeleton into the editor.
var probeTemplates = []probeTemplate{
	{"http", "name: my-http\ntype: http\nurl: \"https://example.com\"\nexpect_status: 200\n"},
	{"websocket", "name: my-ws\ntype: websocket\nurl: \"wss://example.com/ws\"\ncert_expiry_warn: 336h\n"},
	{"ping", "name: my-ping\ntype: ping\nhost: \"192.168.1.1\"\ncount: 3\n"},
	{"tcp", "name: my-port\ntype: tcp\nhost: \"192.168.1.1\"\nport: 22\n"},
	{"postgres", "name: my-db\ntype: postgres\ndsn: \"postgres://user:password@host:5432/db?sslmode=disable\"\nquery: \"SELECT 1\"\nrule: \"== 1\"\n"},
	{"oracle", "name: my-oracle\ntype: oracle\ndsn: \"oracle://user:password@host:1521/SERVICE\"\nquery: \"SELECT status FROM v$instance\"\nrule: \"~ OPEN\"\n"},
	{"redis", "name: my-redis\ntype: redis\nhost: \"10.0.0.5\"\nport: 6379\npassword: \"secret\"\n"},
	{"prometheus", "name: my-prom\ntype: prometheus\nurl: \"http://node:9100/metrics\"\nmetric: \"up\"\nrule: \"> 0\"\n"},
	{"elasticsearch", "name: my-es\ntype: elasticsearch\nurl: \"http://es:9200\"\nindex: \"logs\"\ntimestamp_field: \"@timestamp\"\nrule: \"< 3\"\n"},
	{"smtp", "name: my-smtp\ntype: smtp\nhost: \"smtp.example.com\"\nstarttls: true\ncert_expiry_warn: 336h\n"},
	{"imap", "name: my-imap\ntype: imap\nhost: \"imap.example.com\"\ntls: true\n"},
	{"pop", "name: my-pop\ntype: pop\nhost: \"pop.example.com\"\ntls: true\n"},
	{"dns", "name: my-dns\ntype: dns\nhost: \"9.9.9.9\"\nquery: \"example.com\"\nrecord_type: A\nrule: \"rows > 0\"\n"},
	{"carp", "name: my-carp\ntype: carp\nurl: \"https://fw01.lan\"\napi_key: \"key\"\napi_secret: \"secret\"\ninsecure: true\nexpect_state: any-consistent\n"},
	{"bgp", "name: my-bgp\ntype: bgp\nmode: exporter\nsource_url: \"http://router:9179/metrics\"\nmetric: \"frr_bgp_peer_state\"\npeer: \"203.0.113.1\"\nlocal_as: 65000\npeer_as: 65001\nexpect_state: Established\n"},
}

const probeSkeleton = "name: my-http\ntype: http\nurl: \"https://example.com\"\nexpect_status: 200\n"

// --- handlers ---

func (s *Server) adminHome(w http.ResponseWriter, r *http.Request) {
	s.render(w, s.homeTmpl, "layout", adminHomeData{Title: "Admin — " + s.conf().SiteTitle, Nav: s.navFor(r)})
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	s.renderUsers(w, r, "")
}

func (s *Server) renderUsers(w http.ResponseWriter, r *http.Request, errMsg string) {
	users, err := s.st.ListUsers()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, s.usersTmpl, "layout", adminUsersData{
		Title: "Users — " + s.conf().SiteTitle, Nav: s.navFor(r), Users: users, Error: errMsg,
	})
}

func (s *Server) adminUserCreate(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	username := r.PostFormValue("username")
	password := r.PostFormValue("password")
	role := r.PostFormValue("role")
	if username == "" || (role != "user" && role != "admin") {
		s.renderUsers(w, r, "Username is required and role must be user or admin.")
		return
	}
	if len(password) < 8 {
		s.renderUsers(w, r, "Password must be at least 8 characters.")
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	sc, err := normalizeScope(r.PostFormValue("scope"))
	if err != nil {
		s.renderUsers(w, r, "Invalid scope: "+err.Error())
		return
	}
	if role == "user" && sc == "" {
		s.renderUsers(w, r, "A user needs a scope (e.g. clients/acme): without one it sees nothing.")
		return
	}
	if err := s.st.CreateUser(username, hash, role, time.Now()); err != nil {
		s.renderUsers(w, r, "Could not create user (does the name already exist?).")
		return
	}
	if sc != "" {
		if err := s.st.SetUserScope(username, sc); err != nil {
			slog.Error("setting scope of new user", "user", username, "error", err)
		}
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (s *Server) adminUserPassword(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	username := r.PostFormValue("username")
	password := r.PostFormValue("password")
	if len(password) < 8 {
		s.renderUsers(w, r, "Password must be at least 8 characters.")
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := s.st.SetUserPassword(username, hash); err != nil {
		s.renderUsers(w, r, "User not found.")
		return
	}
	// Invalidate existing sessions so a changed password takes effect everywhere.
	if err := s.st.DeleteUserSessions(username); err != nil {
		slog.Error("invalidating sessions after password change", "user", username, "error", err)
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (s *Server) adminUserRole(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	username := r.PostFormValue("username")
	role := r.PostFormValue("role")
	if role != "user" && role != "admin" {
		s.renderUsers(w, r, "Role must be user or admin.")
		return
	}
	// Never demote the last remaining admin (would lock everyone out).
	if role == "user" && s.wouldRemoveLastAdmin(username) {
		s.renderUsers(w, r, "Cannot demote the last admin.")
		return
	}
	if err := s.st.SetUserRole(username, role); err != nil {
		s.renderUsers(w, r, "User not found.")
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// adminUserScope sets which categories/groups a plain user sees. It takes
// effect on the user's next request: sessions resolve the account every time.
func (s *Server) adminUserScope(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	username := r.PostFormValue("username")
	sc, err := normalizeScope(r.PostFormValue("scope"))
	if err != nil {
		s.renderUsers(w, r, "Invalid scope: "+err.Error())
		return
	}
	if err := s.st.SetUserScope(username, sc); err != nil {
		s.renderUsers(w, r, "User not found.")
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

func (s *Server) adminUserDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	username := r.PostFormValue("username")
	if cur := currentUser(r); cur != nil && cur.Username == username {
		s.renderUsers(w, r, "You cannot delete your own account.")
		return
	}
	if s.wouldRemoveLastAdmin(username) {
		s.renderUsers(w, r, "Cannot delete the last admin.")
		return
	}
	if err := s.st.DeleteUser(username); err != nil {
		s.renderUsers(w, r, "User not found.")
		return
	}
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// wouldRemoveLastAdmin reports whether removing/demoting username would leave no
// admin accounts.
func (s *Server) wouldRemoveLastAdmin(username string) bool {
	users, err := s.st.ListUsers()
	if err != nil {
		return true // fail safe
	}
	admins, targetIsAdmin := 0, false
	for _, u := range users {
		if u.IsAdmin() {
			admins++
			if u.Username == username {
				targetIsAdmin = true
			}
		}
	}
	return targetIsAdmin && admins <= 1
}

// --- probes ---

func (s *Server) adminProbes(w http.ResponseWriter, r *http.Request) {
	s.renderProbes(w, r, "")
}

func (s *Server) renderProbes(w http.ResponseWriter, r *http.Request, errMsg string) {
	rows, err := s.st.ListMonitors()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	probes := make([]probeRow, len(rows))
	for i, m := range rows {
		probes[i] = probeRow{Name: m.Name, Type: m.Type, Group: m.Group, Enabled: m.Enabled}
		// The category lives only in the probe's YAML (disabled probes are not
		// in the live config); a definition that no longer parses shows none.
		if def, err := config.ParseMonitor([]byte(m.YAML)); err == nil {
			probes[i].Category = categoryLabel(def.Category)
		}
	}
	s.render(w, s.probesTmpl, "layout", adminProbesData{
		Title: "Probes — " + s.conf().SiteTitle, Nav: s.navFor(r), Probes: probes, Error: errMsg,
	})
}

func (s *Server) adminProbeNew(w http.ResponseWriter, r *http.Request) {
	deployable, sites, _ := s.deployFields("", probeSkeleton)
	s.render(w, s.probeFormTmpl, "layout", adminProbeFormData{
		Title: "New probe — " + s.conf().SiteTitle, Nav: s.navFor(r), YAML: probeSkeleton, IsNew: true,
		Templates: probeTemplates, Deployable: deployable, AgentSites: sites, Deployed: map[string]bool{},
	})
}

func (s *Server) adminProbeEdit(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	yamlText, _, ok := s.probes.Raw(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	deployable, sites, deployed := s.deployFields(name, yamlText)
	s.render(w, s.probeFormTmpl, "layout", adminProbeFormData{
		Title: name + " — " + s.conf().SiteTitle, Nav: s.navFor(r), Name: name, YAML: yamlText,
		Templates: probeTemplates, Deployable: deployable, AgentSites: sites, Deployed: deployed,
	})
}

// adminProbeDuplicate opens the editor on a copy of an existing probe under a
// free name, so a near-identical probe can be created without retyping it.
// Nothing is written until the form is saved.
func (s *Server) adminProbeDuplicate(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	yamlText, _, ok := s.probes.Raw(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	copyName := s.freeProbeName(name)
	copyYAML := renameProbe(yamlText, copyName)
	deployable, sites, _ := s.deployFields("", copyYAML) // a copy starts undeployed
	s.render(w, s.probeFormTmpl, "layout", adminProbeFormData{
		Title: "New probe — " + s.conf().SiteTitle, Nav: s.navFor(r),
		Name: copyName, YAML: copyYAML, IsNew: true,
		Templates: probeTemplates, Deployable: deployable, AgentSites: sites, Deployed: map[string]bool{},
	})
}

// freeProbeName returns "<base>-copy", falling back to "-copy-2", "-copy-3", …
// when taken. Raw finds disabled probes too, so a copy never collides with one.
func (s *Server) freeProbeName(base string) string {
	candidate := base + "-copy"
	for i := 2; ; i++ {
		if _, _, exists := s.probes.Raw(candidate); !exists {
			return candidate
		}
		candidate = fmt.Sprintf("%s-copy-%d", base, i)
	}
}

// probeNameRe matches the top-level name: line. Indented keys (a header or
// label called "name") start with whitespace and are left alone.
var probeNameRe = regexp.MustCompile(`(?m)^name:.*$`)

// renameProbe rewrites the probe's name, leaving the rest of the document —
// field order, comments, spacing — exactly as the author wrote it.
func renameProbe(yamlText, newName string) string {
	loc := probeNameRe.FindStringIndex(yamlText)
	if loc == nil {
		return "name: " + newName + "\n" + yamlText
	}
	return yamlText[:loc[0]] + "name: " + newName + yamlText[loc[1]:]
}

func (s *Server) adminProbeApply(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	yamlText := r.PostFormValue("yaml")
	isNew := r.PostFormValue("new") == "1"
	// The probe being edited: when the document's name differs, this is a rename
	// and the existing probe (with its history) is renamed rather than duplicated.
	original := r.PostFormValue("original")
	if err := s.probes.Apply(yamlText, original); err != nil {
		deployable, sites, deployed := s.deployFields(original, yamlText)
		title := "Probe — " + s.conf().SiteTitle
		if original != "" {
			title = original + " — " + s.conf().SiteTitle
		}
		// Name round-trips the edited probe's identity into the form's hidden
		// `original` field: dropping it here would turn a rename retried after a
		// validation error into a duplicate probe (or a silent overwrite).
		s.render(w, s.probeFormTmpl, "layout", adminProbeFormData{
			Title: title, Nav: s.navFor(r), Name: original,
			YAML: yamlText, IsNew: isNew, Error: err.Error(), Templates: probeTemplates,
			Deployable: deployable, AgentSites: sites, Deployed: deployed,
		})
		return
	}
	// Persist deployment assignments (which agents run this probe). Only a
	// deployable type may be pushed; anything else clears its deployments.
	if m, err := config.ParseMonitor([]byte(yamlText)); err == nil {
		var sites []string
		if config.IsDeployable(m.Type) {
			sites = r.Form["deploy_site"]
		}
		if err := s.st.SetProbeDeployments(m.Name, sites); err != nil {
			slog.Error("saving probe deployments", "monitor", m.Name, "error", err)
		}
	}
	http.Redirect(w, r, "/admin/probes", http.StatusSeeOther)
}

func (s *Server) adminProbeEnable(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := r.PostFormValue("name")
	on := r.PostFormValue("enabled") == "1"
	if err := s.probes.SetEnabled(name, on); err != nil {
		s.renderProbes(w, r, "Probe not found.")
		return
	}
	http.Redirect(w, r, "/admin/probes", http.StatusSeeOther)
}

func (s *Server) adminProbeDelete(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := r.PostFormValue("name")
	if err := s.probes.Delete(name); err != nil {
		s.renderProbes(w, r, "Probe not found.")
		return
	}
	slog.Info("probe deleted", "name", name)
	http.Redirect(w, r, "/admin/probes", http.StatusSeeOther)
}
