package store

import (
	"errors"
	"testing"
	"time"
)

func TestRenameSiteCarriesHistory(t *testing.T) {
	s := openTemp(t)
	now := time.Now().Truncate(time.Millisecond)
	for _, site := range []string{"Paris DC", "edge2"} {
		if err := s.UpsertAgent(AgentRow{Site: site, URL: "https://" + site, Token: "t-" + site}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InsertResult("Paris DC", "web", now, false, 0, "refused"); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenIncident("Paris DC", "web", "refused", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProbeDeployments("web", []string{"Paris DC"}); err != nil {
		t.Fatal(err)
	}

	if err := s.RenameSite("Paris DC", "edge2"); !errors.Is(err, ErrConflict) {
		t.Errorf("renaming onto an existing agent: err = %v, want ErrConflict", err)
	}
	if err := s.InsertResult("old-node", "web", now, true, time.Millisecond, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameSite("Paris DC", "old-node"); !errors.Is(err, ErrConflict) {
		t.Errorf("renaming onto a name with history: err = %v, want ErrConflict", err)
	}
	if err := s.RenameSite("nobody", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("renaming an unknown agent: err = %v, want ErrNotFound", err)
	}

	if err := s.RenameSite("Paris DC", "edge3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAgent("edge3"); err != nil {
		t.Errorf("agent row not renamed: %v", err)
	}
	if last, ok, _ := s.LatestResult("edge3", "web"); !ok || last.Message != "refused" {
		t.Errorf("results did not follow: %+v %v", last, ok)
	}
	if _, open, _ := s.OpenIncidentStart("edge3", "web"); !open {
		t.Error("the open incident did not follow")
	}
	if sites, _ := s.ProbeDeploymentSites("web"); len(sites) != 1 || sites[0] != "edge3" {
		t.Errorf("deployments = %v", sites)
	}
	if _, ok, _ := s.LatestResult("Paris DC", "web"); ok {
		t.Error("rows left under the old name")
	}

	// agents sort without regard to case: the hub lists them after itself
	agents, _ := s.ListAgents()
	if len(agents) != 2 || agents[0].Site != "edge2" || agents[1].Site != "edge3" {
		t.Errorf("agents = %+v", agents)
	}
}

// Every table with a site column must be renamed along with its node.
func TestSiteTablesCoverSchema(t *testing.T) {
	s := openTemp(t)
	rows, err := s.db.Query(`SELECT m.name FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND p.name = 'site'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	covered := map[string]bool{"agents": true}
	for _, t := range siteTables {
		covered[t] = true
	}
	for rows.Next() {
		var name string
		rows.Scan(&name)
		if !covered[name] {
			t.Errorf("table %s has a site column but RenameSite does not move it (add it to siteTables)", name)
		}
	}
}
