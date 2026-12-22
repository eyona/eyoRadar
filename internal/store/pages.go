package store

import (
	"database/sql"
	"time"
)

// StatusPage is a public, curated status page addressed at /status/{slug}.
type StatusPage struct {
	ID        int64
	Slug      string
	Title     string
	IsDefault bool
	Created   time.Time
}

func (s *Store) CreateStatusPage(slug, title string) error {
	_, err := s.db.Exec(`INSERT INTO status_pages (slug, title, created_at) VALUES (?, ?, ?)`,
		slug, title, time.Now().UnixMilli())
	return err
}

func (s *Store) ListStatusPages() ([]StatusPage, error) {
	rows, err := s.db.Query(`SELECT id, slug, title, is_default, created_at FROM status_pages ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StatusPage
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func scanPage(rows *sql.Rows) (StatusPage, error) {
	var p StatusPage
	var created int64
	var def int
	if err := rows.Scan(&p.ID, &p.Slug, &p.Title, &def, &created); err != nil {
		return StatusPage{}, err
	}
	p.IsDefault = def == 1
	p.Created = time.UnixMilli(created)
	return p, nil
}

func (s *Store) GetStatusPage(slug string) (StatusPage, error) {
	rows, err := s.db.Query(`SELECT id, slug, title, is_default, created_at FROM status_pages WHERE slug = ?`, slug)
	if err != nil {
		return StatusPage{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return StatusPage{}, ErrNotFound
	}
	return scanPage(rows)
}

// DefaultPage returns the status page marked as default, if any.
func (s *Store) DefaultPage() (StatusPage, bool, error) {
	rows, err := s.db.Query(`SELECT id, slug, title, is_default, created_at FROM status_pages WHERE is_default = 1 LIMIT 1`)
	if err != nil {
		return StatusPage{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return StatusPage{}, false, nil
	}
	p, err := scanPage(rows)
	return p, err == nil, err
}

// SetDefaultPage makes slug the single default status page (clearing any other).
func (s *Store) SetDefaultPage(slug string) error {
	return s.withTx(func(tx *sql.Tx) error {
		// Verify the target exists before clearing every page's default flag, so a
		// bad slug can't leave the site with no default page.
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM status_pages WHERE slug = ?`, slug).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(`UPDATE status_pages SET is_default = 0`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE status_pages SET is_default = 1 WHERE slug = ?`, slug)
		return err
	})
}

func (s *Store) DeleteStatusPage(slug string) error {
	return oneRow(s.db.Exec(`DELETE FROM status_pages WHERE slug = ?`, slug))
}

// AddPageMonitor appends a monitor to a page (idempotent); position is the next
// free slot so display order follows insertion order.
func (s *Store) AddPageMonitor(pageID int64, monitor string) error {
	_, err := s.db.Exec(`INSERT INTO status_page_monitors (page_id, monitor, position)
		VALUES (?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM status_page_monitors WHERE page_id = ?))
		ON CONFLICT(page_id, monitor) DO NOTHING`, pageID, monitor, pageID)
	return err
}

func (s *Store) RemovePageMonitor(pageID int64, monitor string) error {
	_, err := s.db.Exec(`DELETE FROM status_page_monitors WHERE page_id = ? AND monitor = ?`, pageID, monitor)
	return err
}

// PageMonitors returns the monitor names on a page, in display order.
func (s *Store) PageMonitors(pageID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT monitor FROM status_page_monitors WHERE page_id = ? ORDER BY position, monitor`, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
