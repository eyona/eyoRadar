package store

import (
	"strings"
	"testing"
	"time"
)

func TestAPITokens(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	if err := s.CreateAPIToken("claude", "eyr_secret", []string{"probes"}, "alice", now); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAPIToken("claude", "eyr_other", []string{"probes"}, "alice", now); err == nil {
		t.Error("a second token with the same name must be refused")
	}
	var stored string
	s.db.QueryRow(`SELECT hash FROM api_tokens WHERE name = 'claude'`).Scan(&stored)
	if strings.Contains(stored, "secret") || stored != HashToken("eyr_secret") {
		t.Errorf("the database must hold only the hash, got %q", stored)
	}
	tok, ok, err := s.APITokenBySecret("eyr_secret", now)
	if err != nil || !ok || tok.Name != "claude" || !tok.Has("probes") || tok.Has("admin") {
		t.Fatalf("lookup = %+v %v %v", tok, ok, err)
	}
	if toks, _ := s.ListAPITokens(); len(toks) != 1 || toks[0].LastUsed.IsZero() {
		t.Errorf("use not recorded: %+v", toks)
	}
	if _, ok, _ := s.APITokenBySecret("eyr_wrong", now); ok {
		t.Error("an unknown secret must not resolve")
	}
	if _, ok, _ := s.APITokenBySecret("", now); ok {
		t.Error("an empty secret must not resolve")
	}
	s.DeleteAPIToken("claude")
	if _, ok, _ := s.APITokenBySecret("eyr_secret", now); ok {
		t.Error("a revoked token must not resolve")
	}
}
