package store

import (
	"errors"
	"testing"
	"time"
)

func TestServiceCRUD(t *testing.T) {
	s := openTemp(t)
	if err := s.CreateService("payments", "Payments API"); err != nil {
		t.Fatal(err)
	}
	sv, err := s.GetService("payments")
	if err != nil || sv.Title != "Payments API" {
		t.Fatalf("service = %+v err=%v", sv, err)
	}

	// Members.
	if err := s.AddServiceMember(sv.ID, "inside", "pay"); err != nil {
		t.Fatal(err)
	}
	s.AddServiceMember(sv.ID, "edge", "pay-ext")
	s.AddServiceMember(sv.ID, "edge", "pay-ext") // idempotent
	members, _ := s.ServiceMembers(sv.ID)
	if len(members) != 2 {
		t.Fatalf("members = %+v", members)
	}
	if err := s.RemoveServiceMember(sv.ID, "inside", "pay"); err != nil {
		t.Fatal(err)
	}
	if members, _ := s.ServiceMembers(sv.ID); len(members) != 1 {
		t.Fatalf("after remove = %+v", members)
	}

	// Deleting the service cascades to its members.
	if err := s.DeleteService("payments"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetService("payments"); !errors.Is(err, ErrNotFound) {
		t.Errorf("service still present: %v", err)
	}
}

func TestResultTargets(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	s.InsertResult("inside", "api", now, true, time.Millisecond, "")
	s.InsertResult("edge", "api", now, false, time.Millisecond, "")
	s.InsertResult("inside", "api", now.Add(time.Second), true, time.Millisecond, "") // dup pair
	targets, err := s.ResultTargets()
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %+v, want 2 distinct", targets)
	}
}

func TestPageServices(t *testing.T) {
	s := openTemp(t)
	s.CreateStatusPage("pub", "Public")
	p, _ := s.GetStatusPage("pub")
	if err := s.AddPageService(p.ID, "payments"); err != nil {
		t.Fatal(err)
	}
	if svcs, _ := s.PageServices(p.ID); len(svcs) != 1 || svcs[0] != "payments" {
		t.Fatalf("page services = %v", svcs)
	}
	s.RemovePageService(p.ID, "payments")
	if svcs, _ := s.PageServices(p.ID); len(svcs) != 0 {
		t.Fatalf("page services after remove = %v", svcs)
	}
}
