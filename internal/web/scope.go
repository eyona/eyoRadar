package web

import (
	"net/http"
	"strings"

	"eyoradar/internal/config"
	"eyoradar/internal/store"
)

// scope is what a restricted account may see: whole categories, or single
// groups within a category. Entries are matched case-insensitively against the
// category's tab label ("internal" for probes without a category) and the
// group name. A nil *scope is unrestricted.
//
// Every dashboard view filters through it — cards, tab and banner tallies,
// incidents, the header indicator, detail pages (404, not 403, so a probe's
// existence is not confirmed) and node pages — so a probe outside the scope
// leaves no trace. A probe the scope cannot place (no local definition, e.g. an
// agent's own probe seen only through results) is hidden: fail closed.
type scope struct {
	cats   map[string]bool    // whole categories
	groups map[[2]string]bool // {category, group}
}

// normalizeScope validates a scope typed by an admin and returns its canonical
// form: lowercased entries, trimmed around the slash, deduplicated, joined by
// ", ". Commas, semicolons and newlines all separate entries.
func normalizeScope(raw string) (string, error) {
	seen := map[string]bool{}
	var out []string
	for _, e := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }) {
		if strings.TrimSpace(e) == "" {
			continue
		}
		e, err := config.NormalizeMatch(e)
		if err != nil {
			return "", err
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return strings.Join(out, ", "), nil
}

// scopeFor returns the restriction applying to u: nil (everything) for an
// admin, or for an anonymous request, which only reaches the dashboard while
// authentication is dormant (no account yet). A plain user sees, and changes,
// only its scope; without one it sees nothing. Fail closed: an account
// created without a scope must not see every client.
func scopeFor(u *store.User) *scope {
	if u == nil || u.IsAdmin() {
		return nil
	}
	sc := &scope{cats: map[string]bool{}, groups: map[[2]string]bool{}}
	for e := range strings.SplitSeq(u.Scope, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if cat, grp, ok := strings.Cut(e, "/"); ok {
			sc.groups[[2]string{strings.TrimSpace(cat), strings.TrimSpace(grp)}] = true
		} else if e != "" {
			sc.cats[e] = true
		}
	}
	// A scope that parses to nothing still restricts — to nothing.
	return sc
}

func requestScope(r *http.Request) *scope { return scopeFor(currentUser(r)) }

// allows reports whether a probe placed in (category, group) is visible.
func (sc *scope) allows(cat, grp string) bool {
	if sc == nil {
		return true
	}
	c := strings.ToLower(categoryLabel(cat))
	return sc.cats[c] || sc.groups[[2]string{c, strings.ToLower(grp)}]
}

// monitor reports whether the named probe is visible, placing it by its local
// definition. Unknown names are hidden from a restricted scope.
func (sc *scope) monitor(cfg *config.Config, name string) bool {
	if sc == nil {
		return true
	}
	for i := range cfg.Monitors {
		if cfg.Monitors[i].Name == name {
			return sc.allows(cfg.Monitors[i].Category, cfg.Monitors[i].Group)
		}
	}
	return false
}

// service reports whether the named service is visible: it sits where the
// dashboard places it (see serviceSlot). Unknown names are hidden.
func (sc *scope) service(cfg *config.Config, name string) bool {
	if sc == nil {
		return true
	}
	for i := range cfg.Services {
		if cfg.Services[i].Name == name {
			return sc.serviceVisible(cfg, cfg.Services[i])
		}
	}
	return false
}

// serviceVisible: the service sits in an allowed slot, and every member is a
// probe this scope may see — its page and card list all members, so a service
// mixing two clients' probes, or a client's with an internal one or an
// agent's own, would show the others to each client. A hidden service's
// members then show on their own, where the scope allows them.
func (sc *scope) serviceVisible(cfg *config.Config, svc config.Service) bool {
	if sc == nil {
		return true
	}
	if !sc.allows(serviceSlot(cfg, svc)) {
		return false
	}
	for _, mem := range svc.Members {
		if !sc.monitor(cfg, mem.Monitor) {
			return false
		}
	}
	return true
}

// serviceSlot is the category and group a service is shown under: those of the
// first local member's monitor that has a group (else of the last local member
// found), else the default (ungrouped) slot. The dashboard and the scope check
// both use it, so a service is visible exactly where it is placed.
func serviceSlot(cfg *config.Config, svc config.Service) (cat, grp string) {
	for _, mem := range svc.Members {
		if mem.Site != cfg.Site || grp != "" {
			continue
		}
		for i := range cfg.Monitors {
			if cfg.Monitors[i].Name == mem.Monitor {
				cat, grp = cfg.Monitors[i].Category, cfg.Monitors[i].Group
				break
			}
		}
	}
	return cat, grp
}
