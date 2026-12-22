package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// embedsSchema holds the status modules other sites may show in an iframe:
// who may show each, how it looks, and its lines.
const embedsSchema = `
CREATE TABLE IF NOT EXISTS embeds (
    slug        TEXT    PRIMARY KEY,
    title       TEXT    NOT NULL DEFAULT '',
    origins     TEXT    NOT NULL DEFAULT '',   -- one per line, e.g. https://example.com
    look        TEXT    NOT NULL DEFAULT '',
    colors      TEXT    NOT NULL DEFAULT '',
    accent      TEXT    NOT NULL DEFAULT '',   -- #rrggbb, empty = the look's own
    lang        TEXT    NOT NULL DEFAULT '',
    confirm_min INTEGER NOT NULL DEFAULT 15,
    uptime      INTEGER NOT NULL DEFAULT 1,
    enabled     INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS embed_rows (
    slug     TEXT    NOT NULL REFERENCES embeds(slug) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    label    TEXT    NOT NULL,
    detail   TEXT    NOT NULL DEFAULT '',
    target   TEXT    NOT NULL,                 -- service:<name> or probe:<name>
    PRIMARY KEY (slug, position)
);
`

// Embed is a status module, with its lines in display order.
type Embed struct {
	Slug       string
	Title      string
	Origins    []string // the only sites that may frame it
	Look       string
	Colors     string
	Accent     string
	Lang       string
	ConfirmMin int  // minutes an outage lasts before the module shows it
	Uptime     bool // show the 30-day availability
	Enabled    bool
	Rows       []EmbedRow
}

// EmbedRow is one line: what the visitor reads, and what measures it.
type EmbedRow struct {
	Label  string
	Detail string
	Target string // service:<name> or probe:<name>
}

const embedCols = `slug, title, origins, look, colors, accent, lang, confirm_min, uptime, enabled`

func scanEmbed(scan func(...any) error) (Embed, error) {
	var e Embed
	var origins string
	err := scan(&e.Slug, &e.Title, &origins, &e.Look, &e.Colors, &e.Accent, &e.Lang, &e.ConfirmMin, &e.Uptime, &e.Enabled)
	e.Origins = strings.Fields(origins)
	return e, err
}

// ListEmbeds returns every module, without its lines.
func (s *Store) ListEmbeds() ([]Embed, error) {
	rows, err := s.db.Query(`SELECT ` + embedCols + ` FROM embeds ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Embed
	for rows.Next() {
		e, err := scanEmbed(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetEmbed returns one module with its lines, or ErrNotFound.
func (s *Store) GetEmbed(slug string) (Embed, error) {
	e, err := scanEmbed(s.db.QueryRow(`SELECT `+embedCols+` FROM embeds WHERE slug = ?`, slug).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Embed{}, ErrNotFound
	}
	if err != nil {
		return Embed{}, err
	}
	rows, err := s.db.Query(`SELECT label, detail, target FROM embed_rows WHERE slug = ? ORDER BY position`, slug)
	if err != nil {
		return Embed{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r EmbedRow
		if err := rows.Scan(&r.Label, &r.Detail, &r.Target); err != nil {
			return Embed{}, err
		}
		e.Rows = append(e.Rows, r)
	}
	return e, rows.Err()
}

// CreateEmbed inserts a new module; it fails when the slug is taken.
func (s *Store) CreateEmbed(e Embed, at time.Time) error {
	return s.withTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO embeds (`+embedCols+`, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			e.Slug, e.Title, strings.Join(e.Origins, "\n"), e.Look, e.Colors, e.Accent, e.Lang, e.ConfirmMin, e.Uptime, e.Enabled,
			at.UnixMilli()); err != nil {
			return err
		}
		return writeEmbedRows(tx, e)
	})
}

// UpdateEmbed replaces a module's settings and lines.
func (s *Store) UpdateEmbed(e Embed) error {
	return s.withTx(func(tx *sql.Tx) error {
		if err := oneRow(tx.Exec(`UPDATE embeds SET title=?, origins=?, look=?, colors=?, accent=?, lang=?, confirm_min=?, uptime=?, enabled=? WHERE slug=?`,
			e.Title, strings.Join(e.Origins, "\n"), e.Look, e.Colors, e.Accent, e.Lang, e.ConfirmMin, e.Uptime, e.Enabled, e.Slug)); err != nil {
			return err
		}
		return writeEmbedRows(tx, e)
	})
}

func writeEmbedRows(tx *sql.Tx, e Embed) error {
	if _, err := tx.Exec(`DELETE FROM embed_rows WHERE slug = ?`, e.Slug); err != nil {
		return err
	}
	for i, r := range e.Rows {
		if _, err := tx.Exec(`INSERT INTO embed_rows (slug, position, label, detail, target) VALUES (?,?,?,?,?)`,
			e.Slug, i, r.Label, r.Detail, r.Target); err != nil {
			return err
		}
	}
	return nil
}

// DeleteEmbed removes a module and its lines.
func (s *Store) DeleteEmbed(slug string) error {
	return s.withTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM embed_rows WHERE slug = ?`, slug); err != nil {
			return err
		}
		return oneRow(tx.Exec(`DELETE FROM embeds WHERE slug = ?`, slug))
	})
}
