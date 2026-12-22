package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/auth"
)

func TestAdminSettingsSave(t *testing.T) {
	srv, st := adminServer(t, newFakeProbes())
	hash, _ := auth.HashPassword("password1")
	st.CreateUser("alice", hash, "admin", time.Now())
	ac := login(t, srv, "alice", "password1")

	// The settings screen loads.
	if rec := do(srv, "GET", "/admin/settings", nil, ac); rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/settings = %d", rec.Code)
	}

	// Save valid settings → redirect, and they persist.
	form := url.Values{
		"site_title": {"My Status"}, "consolidation": {"any-up"},
		"default_interval": {"45s"}, "default_timeout": {"8s"},
		"default_failure_threshold": {"2"}, "default_realert": {"1h"},
		"default_alerts": {"ops, sms"}, "auto_service_by_name": {"1"},
	}
	if rec := do(srv, "POST", "/admin/settings/save", form, ac); rec.Code != http.StatusSeeOther {
		t.Fatalf("save valid = %d", rec.Code)
	}
	set, ok, err := st.GetSettings()
	if err != nil || !ok {
		t.Fatalf("settings not saved: ok=%v err=%v", ok, err)
	}
	if set.SiteTitle != "My Status" || set.Consolidation != "any-up" || set.DefaultInterval != "45s" {
		t.Errorf("settings = %+v", set)
	}
	if !set.AutoServiceByName {
		t.Error("auto_service_by_name not saved")
	}
	if len(set.DefaultAlerts) != 2 || set.DefaultAlerts[0] != "ops" || set.DefaultAlerts[1] != "sms" {
		t.Errorf("default alerts = %v", set.DefaultAlerts)
	}

	// Invalid duration → re-render with error, no redirect.
	bad := url.Values{
		"site_title": {"x"}, "consolidation": {"all-up"},
		"default_interval": {"fast"}, "default_timeout": {"8s"},
		"default_failure_threshold": {"3"}, "default_realert": {"0s"},
	}
	rec := do(srv, "POST", "/admin/settings/save", bad, ac)
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "invalid default interval") {
		t.Errorf("invalid interval not reported: code=%d", rec.Code)
	}

	// Invalid consolidation is rejected too.
	bad.Set("default_interval", "30s")
	bad.Set("consolidation", "most")
	rec = do(srv, "POST", "/admin/settings/save", bad, ac)
	if !strings.Contains(rec.Body.String(), "consolidation must be") {
		t.Errorf("invalid consolidation not reported")
	}
}
