package store

import (
	"testing"
	"time"
)

func TestDeleteUserSessions(t *testing.T) {
	s := openTemp(t)
	if err := s.CreateUser("alice", "pbkdf2$1$x$y", "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	u, err := s.GetUser("alice")
	if err != nil {
		t.Fatal(err)
	}
	s.CreateSession("tok1", u.ID, time.Now().Add(time.Hour))
	s.CreateSession("tok2", u.ID, time.Now().Add(time.Hour))
	if _, err := s.SessionUser("tok1"); err != nil {
		t.Fatalf("session should exist: %v", err)
	}
	if err := s.DeleteUserSessions("alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser("tok1"); err == nil {
		t.Error("tok1 should be gone after DeleteUserSessions")
	}
	if _, err := s.SessionUser("tok2"); err == nil {
		t.Error("tok2 should be gone after DeleteUserSessions")
	}
}
