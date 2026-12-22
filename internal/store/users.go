package store

import (
	"database/sql"
	"errors"
	"time"
)

// ErrNotFound is returned when a lookup (user, session, page) has no match.
var ErrNotFound = errors.New("not found")

// ErrConflict means the target name is already taken.
var ErrConflict = errors.New("name already in use")

type User struct {
	ID       int64
	Username string
	PassHash string
	Role     string // "user" | "admin"
	// Scope restricts what a plain user sees on the dashboard: a normalized,
	// comma-separated list of "category" or "category/group" entries. Empty =
	// everything. Ignored for admins. Parsed and enforced by the web package.
	Scope   string
	Created time.Time
}

func (u User) IsAdmin() bool { return u.Role == "admin" }

// CountUsers reports how many accounts exist. Zero means auth is dormant and
// the dashboard stays public (backward compatibility).
func (s *Store) CountUsers() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// UpsertUser creates the user, or updates the password/role of an existing one
// (used by the -adduser CLI to bootstrap or reset an admin).
func (s *Store) UpsertUser(username, passHash, role string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO users (username, pass_hash, role, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET pass_hash = excluded.pass_hash, role = excluded.role`,
		username, passHash, role, at.UnixMilli())
	return err
}

// CreateUser inserts a new account; it fails if the username already exists.
func (s *Store) CreateUser(username, passHash, role string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO users (username, pass_hash, role, created_at) VALUES (?, ?, ?, ?)`,
		username, passHash, role, at.UnixMilli())
	return err
}

func (s *Store) GetUser(username string) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT id, username, pass_hash, role, scope, created_at FROM users WHERE username = ?`, username))
}

func (s *Store) GetUserByID(id int64) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT id, username, pass_hash, role, scope, created_at FROM users WHERE id = ?`, id))
}

func scanUser(row *sql.Row) (User, error) {
	var u User
	var created int64
	err := row.Scan(&u.ID, &u.Username, &u.PassHash, &u.Role, &u.Scope, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.Created = time.UnixMilli(created)
	return u, nil
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT id, username, pass_hash, role, scope, created_at FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var created int64
		if err := rows.Scan(&u.ID, &u.Username, &u.PassHash, &u.Role, &u.Scope, &created); err != nil {
			return nil, err
		}
		u.Created = time.UnixMilli(created)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) SetUserPassword(username, passHash string) error {
	res, err := s.db.Exec(`UPDATE users SET pass_hash = ? WHERE username = ?`, passHash, username)
	return oneRow(res, err)
}

func (s *Store) SetUserRole(username, role string) error {
	res, err := s.db.Exec(`UPDATE users SET role = ? WHERE username = ?`, role, username)
	return oneRow(res, err)
}

// SetUserScope replaces a user's dashboard scope (already normalized by the
// caller; empty lifts the restriction).
func (s *Store) SetUserScope(username, scope string) error {
	res, err := s.db.Exec(`UPDATE users SET scope = ? WHERE username = ?`, scope, username)
	return oneRow(res, err)
}

func (s *Store) DeleteUser(username string) error {
	res, err := s.db.Exec(`DELETE FROM users WHERE username = ?`, username)
	return oneRow(res, err)
}

// --- sessions ---

// CreateSession stores a session token for a user with the given expiry.
func (s *Store) CreateSession(token string, userID int64, expires time.Time) error {
	_, err := s.db.Exec(`INSERT INTO sessions (token, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		token, userID, time.Now().UnixMilli(), expires.UnixMilli())
	return err
}

// SessionUser returns the (unexpired) user for a session token.
func (s *Store) SessionUser(token string) (User, error) {
	var u User
	var created int64
	var expires int64
	err := s.db.QueryRow(`SELECT u.id, u.username, u.pass_hash, u.role, u.scope, u.created_at, se.expires_at
		FROM sessions se JOIN users u ON u.id = se.user_id WHERE se.token = ?`, token).
		Scan(&u.ID, &u.Username, &u.PassHash, &u.Role, &u.Scope, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if time.Now().UnixMilli() > expires {
		s.DeleteSession(token) // opportunistic cleanup
		return User{}, ErrNotFound
	}
	u.Created = time.UnixMilli(created)
	return u, nil
}

func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token = ?`, token)
	return err
}

// DeleteUserSessions removes all of a user's sessions (e.g. after a password
// change), forcing re-authentication everywhere.
func (s *Store) DeleteUserSessions(username string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)`, username)
	return err
}

// PruneSessions removes expired sessions.
func (s *Store) PruneSessions() error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, time.Now().UnixMilli())
	return err
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
