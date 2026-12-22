package config

import (
	"slices"
	"strings"
	"testing"
)

func routedConfig(routes ...AlertRoute) *Config {
	return &Config{
		Defaults:    Defaults{Alerts: []string{"ops"}},
		Alerts:      map[string]Alert{"ops": {URL: "x"}, "slack-acme": {URL: "x"}, "slack-clients": {URL: "x"}},
		AlertRoutes: routes,
	}
}

func alertsOf(t *testing.T, c *Config, ms ...Monitor) map[string][]string {
	t.Helper()
	for i := range ms {
		ms[i].Type, ms[i].Host = "ping", "h"
	}
	if err := c.SetMonitors(ms); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, m := range c.Monitors {
		out[m.Name] = m.Alerts
	}
	return out
}

func TestAlertRoutes(t *testing.T) {
	c := routedConfig(
		AlertRoute{Match: "Clients", Alerts: []string{"slack-clients"}},
		AlertRoute{Match: "clients / ACME", Alerts: []string{"slack-acme"}, Replace: true},
		AlertRoute{Match: "internal", Alerts: []string{"ops"}}, // already a default: no duplicate
	)
	got := alertsOf(t, c,
		Monitor{Name: "acme-web", Category: "Clients", Group: "Acme"},
		Monitor{Name: "globex-web", Category: "Clients", Group: "Globex"},
		Monitor{Name: "acme-own", Category: "Clients", Group: "Acme", Alerts: []string{"ops"}},
		Monitor{Name: "acme-quiet", Category: "Clients", Group: "Acme", Alerts: []string{}},
		Monitor{Name: "router"},
		Monitor{Name: "lab", Category: "Lab"},
	)
	want := map[string][]string{
		"acme-web":   {"slack-acme"},           // group route, replace: beats the category's
		"globex-web": {"ops", "slack-clients"}, // category route, added to the defaults
		"acme-own":   {"ops"},                  // the probe's own list wins
		"acme-quiet": {},                       // ... even an empty one
		"router":     {"ops"},                  // "internal" = no category; deduplicated
		"lab":        {"ops"},                  // no route: the defaults
	}
	for name, w := range want {
		if !slices.Equal(got[name], w) {
			t.Errorf("%s alerts = %v, want %v", name, got[name], w)
		}
	}
	if c.AlertRoutes[1].Match != "clients/acme" {
		t.Errorf("selector not canonicalized: %q", c.AlertRoutes[1].Match)
	}
}

func TestAlertRouteMute(t *testing.T) {
	c := routedConfig(AlertRoute{Match: "clients/test", Replace: true})
	got := alertsOf(t, c, Monitor{Name: "t", Category: "clients", Group: "test"})
	if got["t"] == nil || len(got["t"]) != 0 {
		t.Errorf("a replace route without channels should mute its probes, got %v", got["t"])
	}
}

func TestAlertRoutesValidation(t *testing.T) {
	for _, tc := range []struct {
		route AlertRoute
		want  string
	}{
		{AlertRoute{Match: "a/b/c", Alerts: []string{"ops"}}, "expected category or category/group"},
		{AlertRoute{Match: "clients/", Alerts: []string{"ops"}}, "empty category or group"},
		{AlertRoute{Match: "clients", Alerts: []string{"nope"}}, `unknown alert "nope"`},
		{AlertRoute{Match: "clients"}, "no channels"},
	} {
		c := routedConfig(tc.route)
		err := c.SetMonitors(nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("route %+v: error %v, want %q", tc.route, err, tc.want)
		}
	}
	c := routedConfig(AlertRoute{Match: "Clients", Alerts: []string{"ops"}}, AlertRoute{Match: "clients", Alerts: []string{"ops"}})
	if err := c.SetMonitors(nil); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("two routes for one selector: error %v, want duplicate", err)
	}
}
