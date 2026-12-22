package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// tokensSchema holds the admin API tokens: only a SHA-256 of each token is
// kept, so the database never holds a usable secret; the token itself is shown
// once, when created.
const tokensSchema = `
CREATE TABLE IF NOT EXISTS api_tokens (
    name         TEXT    PRIMARY KEY,
    hash         TEXT    NOT NULL UNIQUE,
    scopes       TEXT    NOT NULL DEFAULT '',   -- comma-separated: probes
    created_by   TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL DEFAULT 0
);
`

// APIToken is a named admin API token (its secret is never stored).
type APIToken struct {
	Name      string
	Scopes    []string
	CreatedBy string
	CreatedAt time.Time
	LastUsed  time.Time // zero: never used
}

// Has reports whether the token carries a scope.
func (t APIToken) Has(scope string) bool {
	for _, s := range t.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// HashToken is the stored form of a token.
func HashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreateAPIToken(name, secret string, scopes []string, by string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO api_tokens (name, hash, scopes, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
		name, HashToken(secret), strings.Join(scopes, ","), by, at.UnixMilli())
	return err
}

func scanToken(sc interface{ Scan(...any) error }) (APIToken, error) {
	var t APIToken
	var scopes string
	var created, used int64
	err := sc.Scan(&t.Name, &scopes, &t.CreatedBy, &created, &used)
	if scopes != "" {
		t.Scopes = strings.Split(scopes, ",")
	}
	t.CreatedAt = time.UnixMilli(created)
	if used != 0 {
		t.LastUsed = time.UnixMilli(used)
	}
	return t, err
}

// APITokenBySecret resolves a presented token and records its use; ok is false
// for an unknown (or revoked) token.
func (s *Store) APITokenBySecret(secret string, at time.Time) (APIToken, bool, error) {
	if secret == "" {
		return APIToken{}, false, nil
	}
	h := HashToken(secret)
	t, err := scanToken(s.db.QueryRow(`SELECT name, scopes, created_by, created_at, last_used_at
		FROM api_tokens WHERE hash = ?`, h))
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, false, nil
	}
	if err != nil {
		return APIToken{}, false, err
	}
	_, err = s.db.Exec(`UPDATE api_tokens SET last_used_at = ? WHERE hash = ?`, at.UnixMilli(), h)
	return t, true, err
}

func (s *Store) ListAPITokens() ([]APIToken, error) {
	rows, err := s.db.Query(`SELECT name, scopes, created_by, created_at, last_used_at FROM api_tokens ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes a token: the next request carrying it is refused.
func (s *Store) DeleteAPIToken(name string) error {
	return oneRow(s.db.Exec(`DELETE FROM api_tokens WHERE name = ?`, name))
}
