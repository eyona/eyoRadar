package store

import "testing"

func TestProbeDeployments(t *testing.T) {
	s := openTemp(t)

	if err := s.SetProbeDeployments("web", []string{"ext", "edge2", ""}); err != nil {
		t.Fatal(err)
	}
	sites, _ := s.ProbeDeploymentSites("web")
	if len(sites) != 2 || sites[0] != "edge2" || sites[1] != "ext" {
		t.Errorf("deployment sites = %v", sites)
	}
	if mons, _ := s.AssignedMonitors("ext"); len(mons) != 1 || mons[0] != "web" {
		t.Errorf("assigned to ext = %v", mons)
	}

	// Replacing the set is authoritative, not additive.
	if err := s.SetProbeDeployments("web", []string{"ext"}); err != nil {
		t.Fatal(err)
	}
	if mons, _ := s.AssignedMonitors("edge2"); len(mons) != 0 {
		t.Errorf("edge2 should be cleared: %v", mons)
	}

	// Clearing the probe's deployments (empty set) removes everything.
	if err := s.SetProbeDeployments("web", nil); err != nil {
		t.Fatal(err)
	}
	if sites, _ := s.ProbeDeploymentSites("web"); len(sites) != 0 {
		t.Errorf("deployments not cleared: %v", sites)
	}
}

func TestAgentSiteByToken(t *testing.T) {
	s := openTemp(t)
	s.UpsertAgent(AgentRow{Site: "ext", URL: "http://x", Token: "s3cret"})

	if site, ok, _ := s.AgentSiteByToken("s3cret"); !ok || site != "ext" {
		t.Errorf("token lookup = %q, %v", site, ok)
	}
	if _, ok, _ := s.AgentSiteByToken("wrong"); ok {
		t.Error("wrong token must not match")
	}
	if _, ok, _ := s.AgentSiteByToken(""); ok {
		t.Error("empty token must not match")
	}
}

func TestUpsertManagedMonitorProtectsLocal(t *testing.T) {
	s := openTemp(t)

	// A locally-defined probe must never be clobbered by a master push.
	s.UpsertMonitor("web", "http", "Local", "name: web\ntype: http\nurl: http://local\n")
	if err := s.UpsertManagedMonitor("web", "http", "Pushed", "name: web\ntype: http\nurl: http://pushed\n"); err != nil {
		t.Fatal(err)
	}
	m, _ := s.GetMonitor("web")
	if m.Source != "" || m.Group != "Local" {
		t.Errorf("local probe was overwritten by a push: %+v", m)
	}

	// A brand-new managed probe is created as source='hub'.
	if err := s.UpsertManagedMonitor("pub", "http", "", "name: pub\ntype: http\nurl: http://pub\n"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.GetMonitor("pub"); m.Source != "hub" {
		t.Errorf("managed probe source = %q, want hub", m.Source)
	}
}
