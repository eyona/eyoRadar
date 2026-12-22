package store

import (
	"database/sql"
	"testing"
	"time"
)

// TestRenameMonitorKeepsHistory: renaming must carry results, incidents,
// rollups, service membership, page entries and deployments — not orphan them.
func TestRenameMonitorKeepsHistory(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.UpsertMonitor("old", "http", "grp", "name: old\ntype: http\nurl: http://x\n")
	// History on two sites (a master holds its agents' rows too).
	s.InsertResult("hub", "old", now.Add(-time.Hour), true, 10*time.Millisecond, "")
	s.InsertResult("edge1", "old", now, true, 20*time.Millisecond, "")
	s.OpenIncident("hub", "old", "boom", now.Add(-time.Hour))
	s.RollupHourlySince(now.Add(-2 * time.Hour))
	// Membership, page entry, deployment.
	s.CreateService("svc", "Svc")
	svc, _ := s.GetService("svc")
	s.AddServiceMember(svc.ID, "hub", "old")
	s.CreateStatusPage("p", "P")
	page, _ := s.GetStatusPage("p")
	s.AddPageMonitor(page.ID, "old")
	s.SetProbeDeployments("old", []string{"edge1"})

	if err := s.RenameMonitor("old", "new"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetMonitor("new"); err != nil {
		t.Fatalf("renamed monitor missing: %v", err)
	}
	if _, err := s.GetMonitor("old"); err == nil {
		t.Error("old name should be gone (rename, not copy)")
	}
	for _, site := range []string{"hub", "edge1"} {
		if rows, _ := s.RecentResults(site, "new", 10); len(rows) != 1 {
			t.Errorf("%s: results did not follow the rename: %d", site, len(rows))
		}
		if rows, _ := s.RecentResults(site, "old", 10); len(rows) != 0 {
			t.Errorf("%s: results left under the old name", site)
		}
	}
	if open, _ := s.HasOpenIncident("hub", "new"); !open {
		t.Error("incident did not follow the rename")
	}
	if _, count, _ := s.UptimeFromRollup("hub", "new", now.Add(-3*time.Hour)); count == 0 {
		t.Error("hourly rollup did not follow the rename")
	}
	if members, _ := s.ServiceMembers(svc.ID); len(members) != 1 || members[0].Monitor != "new" {
		t.Errorf("service membership did not follow: %+v", members)
	}
	if mons, _ := s.PageMonitors(page.ID); len(mons) != 1 || mons[0] != "new" {
		t.Errorf("status-page entry did not follow: %v", mons)
	}
	if sites, _ := s.ProbeDeploymentSites("new"); len(sites) != 1 || sites[0] != "edge1" {
		t.Errorf("deployment did not follow: %v", sites)
	}

	// Renaming onto an existing name is refused; an unknown probe is not found.
	s.UpsertMonitor("other", "http", "", "name: other\ntype: http\nurl: http://y\n")
	if err := s.RenameMonitor("new", "other"); err == nil {
		t.Error("expected a conflict when the target name already exists")
	}
	if err := s.RenameMonitor("ghost", "whatever"); err != ErrNotFound {
		t.Errorf("rename ghost = %v, want ErrNotFound", err)
	}
}

// TestRenameMonitorOntoLeftovers: rows under the target name may already exist
// in the primary-keyed reference tables (leftovers of a deleted probe on an
// old database, or same-named probes across sites). The rename must merge into
// them, not abort on a UNIQUE constraint and leave the name untakeable.
func TestRenameMonitorOntoLeftovers(t *testing.T) {
	s := openTemp(t)
	now := time.Now()

	// "gone" once existed: it left rollup buckets, a service membership, a page
	// entry and a deployment — but no monitors row (the old delete paths never
	// cleaned these tables).
	s.InsertResult("hub", "gone", now.Add(-30*time.Minute), true, 5*time.Millisecond, "")
	s.RollupHourlySince(now.Add(-2 * time.Hour))
	if err := s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM results WHERE monitor = 'gone'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.CreateService("svc", "Svc")
	svc, _ := s.GetService("svc")
	s.AddServiceMember(svc.ID, "hub", "gone")
	s.CreateStatusPage("p", "P")
	page, _ := s.GetStatusPage("p")
	s.AddPageMonitor(page.ID, "gone")
	s.SetProbeDeployments("gone", []string{"edge1"})

	// "web" is live, with a bucket in the same hour as gone's leftover, and the
	// same service/page/deployment references.
	s.UpsertMonitor("web", "http", "", "name: web\ntype: http\nurl: http://x\n")
	s.InsertResult("hub", "web", now.Add(-20*time.Minute), true, 15*time.Millisecond, "")
	s.RollupHourlySince(now.Add(-2 * time.Hour))
	s.AddServiceMember(svc.ID, "hub", "web")
	s.AddPageMonitor(page.ID, "web")
	s.SetProbeDeployments("web", []string{"edge1"})

	if err := s.RenameMonitor("web", "gone"); err != nil {
		t.Fatalf("rename onto leftover rows must merge, got: %v", err)
	}
	// The colliding rollup buckets merged: both probes' checks count.
	if _, count, _ := s.UptimeFromRollup("hub", "gone", now.Add(-3*time.Hour)); count != 2 {
		t.Errorf("merged rollup total = %d, want 2", count)
	}
	if members, _ := s.ServiceMembers(svc.ID); len(members) != 1 || members[0].Monitor != "gone" {
		t.Errorf("membership not deduplicated: %+v", members)
	}
	if mons, _ := s.PageMonitors(page.ID); len(mons) != 1 || mons[0] != "gone" {
		t.Errorf("page entry not deduplicated: %v", mons)
	}
	if sites, _ := s.ProbeDeploymentSites("gone"); len(sites) != 1 || sites[0] != "edge1" {
		t.Errorf("deployment not deduplicated: %v", sites)
	}
}

// TestDeleteMonitorFullyLeavesNoReferences: a full delete must clean the
// reference tables too, so nothing lingers to collide with a later rename and
// no rollup rows inflate a silent node's probe count.
func TestDeleteMonitorFullyLeavesNoReferences(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.UpsertMonitor("web", "http", "", "name: web\ntype: http\nurl: http://x\n")
	s.InsertResult("local", "web", now, false, time.Millisecond, "boom")
	s.OpenIncident("local", "web", "boom", now)
	s.RollupHourlySince(now.Add(-time.Hour))
	s.CreateService("svc", "Svc")
	svc, _ := s.GetService("svc")
	s.AddServiceMember(svc.ID, "local", "web")
	s.CreateStatusPage("p", "P")
	page, _ := s.GetStatusPage("p")
	s.AddPageMonitor(page.ID, "web")
	s.SetProbeDeployments("web", []string{"edge1"})

	if err := s.DeleteMonitorFully("local", "web"); err != nil {
		t.Fatal(err)
	}
	if _, count, _ := s.UptimeFromRollup("local", "web", now.Add(-2*time.Hour)); count != 0 {
		t.Errorf("rollup rows survived the delete (count=%d)", count)
	}
	if members, _ := s.ServiceMembers(svc.ID); len(members) != 0 {
		t.Errorf("service membership survived: %+v", members)
	}
	if mons, _ := s.PageMonitors(page.ID); len(mons) != 0 {
		t.Errorf("page entry survived: %v", mons)
	}
	if sites, _ := s.ProbeDeploymentSites("web"); len(sites) != 0 {
		t.Errorf("deployments survived: %v", sites)
	}
}
