package config

import (
	"fmt"
	"strings"
)

// AlertRoute sends the alerts of every probe placed in a category, or in one
// group of a category, to its channels. A probe's own `alerts:` list (even an
// empty one) always wins; a group route beats its category's route.
type AlertRoute struct {
	// Match is "category" or "category/group", matched case-insensitively
	// against the dashboard tab ("internal" for probes without a category) and
	// the group — the same selectors as a user's scope.
	Match  string   `yaml:"match"`
	Alerts []string `yaml:"alerts"`
	// Replace sends to the route's channels only; false (the default) sends to
	// the default channels as well, so the operators keep seeing everything.
	Replace bool `yaml:"replace,omitempty"`
}

// NormalizeMatch returns the canonical form of a category or category/group
// selector: lowercased, trimmed around the slash.
func NormalizeMatch(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	parts := strings.Split(e, "/")
	if len(parts) > 2 {
		return "", fmt.Errorf("%q: expected category or category/group", e)
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if parts[i] == "" {
			return "", fmt.Errorf("%q: empty category or group", e)
		}
	}
	return strings.Join(parts, "/"), nil
}

// matchCategory is the selector form of a probe's category: its dashboard tab
// label, lowercased ("internal" when it has none — see web.categoryLabel).
func matchCategory(cat string) string {
	if cat == "" {
		return "internal"
	}
	return strings.ToLower(cat)
}

// RouteFor returns the route that applies to a probe placed in (cat, grp): the
// group's route, else the category's.
func (c *Config) RouteFor(cat, grp string) (AlertRoute, bool) {
	mc := matchCategory(cat)
	var catRoute *AlertRoute
	for i := range c.AlertRoutes {
		r := &c.AlertRoutes[i]
		switch {
		case grp != "" && r.Match == mc+"/"+strings.ToLower(grp):
			return *r, true
		case r.Match == mc:
			catRoute = r
		}
	}
	if catRoute != nil {
		return *catRoute, true
	}
	return AlertRoute{}, false
}

// routedAlerts is the channel list of a probe that declares none: the default
// channels, plus (or replaced by) those of the route covering its placement.
func (c *Config) routedAlerts(cat, grp string) []string {
	r, ok := c.RouteFor(cat, grp)
	if !ok {
		return c.Defaults.Alerts
	}
	var out []string
	if !r.Replace {
		out = append(out, c.Defaults.Alerts...)
	}
	for _, a := range r.Alerts {
		if !containsString(out, a) {
			out = append(out, a)
		}
	}
	if out == nil {
		out = []string{} // a replace route with no channels mutes the group
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// validateRoutes checks every route: a valid, unique selector (applyDefaults
// has canonicalized it) and defined channels. Only a replace route may have none (it mutes its probes).
func (c *Config) validateRoutes() error {
	seen := map[string]bool{}
	for _, r := range c.AlertRoutes {
		m, err := NormalizeMatch(r.Match)
		if err != nil {
			return fmt.Errorf("alert route: %w", err)
		}
		if seen[m] {
			return fmt.Errorf("alert route %q: duplicate", m)
		}
		seen[m] = true
		if len(r.Alerts) == 0 && !r.Replace {
			return fmt.Errorf("alert route %q: no channels (to silence the group, set replace: true)", m)
		}
		for _, a := range r.Alerts {
			if _, ok := c.Alerts[a]; !ok {
				return fmt.Errorf("alert route %q: unknown alert %q (defined alerts: %s)",
					m, a, strings.Join(alertNames(c.Alerts), ", "))
			}
		}
	}
	return nil
}

// GroupSelector is the "category/group" selector of a probe's placement, as a
// route or a scope writes it; "" for a probe without a group.
func GroupSelector(cat, grp string) string {
	grp = strings.ToLower(strings.TrimSpace(grp))
	if grp == "" {
		return ""
	}
	return matchCategory(strings.TrimSpace(cat)) + "/" + grp
}
