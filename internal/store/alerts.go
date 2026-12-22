package store

import (
	"database/sql"
	"encoding/json"
)

// AlertRow is a named notifier stored in the database (managed config).
type AlertRow struct {
	Name         string
	Type         string // "" | shoutrrr | freemobile | signal
	URL          string
	Username     string
	Password     string
	Number       string
	Recipients   []string
	FallbackURLs []string // signal: extra gateway endpoints tried in order (HA)
}

func (s *Store) CountAlerts() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM alerts`).Scan(&n)
	return n, err
}

const alertCols = `name, type, url, username, password, number, recipients, fallback_urls`

func (s *Store) ListAlerts() ([]AlertRow, error) {
	rows, err := s.db.Query(`SELECT ` + alertCols + ` FROM alerts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertRow
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAlert(name string) (AlertRow, error) {
	rows, err := s.db.Query(`SELECT `+alertCols+` FROM alerts WHERE name = ?`, name)
	if err != nil {
		return AlertRow{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return AlertRow{}, ErrNotFound
	}
	return scanAlert(rows)
}

func scanAlert(rows *sql.Rows) (AlertRow, error) {
	var a AlertRow
	var recipients, fallbacks string
	if err := rows.Scan(&a.Name, &a.Type, &a.URL, &a.Username, &a.Password, &a.Number, &recipients, &fallbacks); err != nil {
		return AlertRow{}, err
	}
	if err := unmarshalList(recipients, &a.Recipients); err != nil {
		return AlertRow{}, err
	}
	if err := unmarshalList(fallbacks, &a.FallbackURLs); err != nil {
		return AlertRow{}, err
	}
	return a, nil
}

func unmarshalList(s string, out *[]string) error {
	if s == "" {
		return nil
	}
	return json.Unmarshal([]byte(s), out)
}

func (s *Store) UpsertAlert(a AlertRow) error {
	recipients, err := json.Marshal(a.Recipients)
	if err != nil {
		return err
	}
	fallbacks, err := json.Marshal(a.FallbackURLs)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO alerts (name, type, url, username, password, number, recipients, fallback_urls)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET type = excluded.type, url = excluded.url,
			username = excluded.username, password = excluded.password,
			number = excluded.number, recipients = excluded.recipients,
			fallback_urls = excluded.fallback_urls`,
		a.Name, a.Type, a.URL, a.Username, a.Password, a.Number, string(recipients), string(fallbacks))
	return err
}

func (s *Store) DeleteAlert(name string) error {
	return oneRow(s.db.Exec(`DELETE FROM alerts WHERE name = ?`, name))
}

// AlertRouteRow routes the alerts of a category or category/group (Selector)
// to channels, in addition to the defaults or (Replace) instead of them.
type AlertRouteRow struct {
	Selector string
	Alerts   []string
	Replace  bool
}

func (s *Store) CountAlertRoutes() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM alert_routes`).Scan(&n)
	return n, err
}

func (s *Store) ListAlertRoutes() ([]AlertRouteRow, error) {
	rows, err := s.db.Query(`SELECT selector, alerts, replace_defaults FROM alert_routes ORDER BY selector`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertRouteRow
	for rows.Next() {
		var r AlertRouteRow
		var alerts string
		if err := rows.Scan(&r.Selector, &alerts, &r.Replace); err != nil {
			return nil, err
		}
		if err := unmarshalList(alerts, &r.Alerts); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertAlertRoute(r AlertRouteRow) error {
	alerts, err := json.Marshal(r.Alerts)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO alert_routes (selector, alerts, replace_defaults) VALUES (?, ?, ?)
		ON CONFLICT(selector) DO UPDATE SET alerts = excluded.alerts, replace_defaults = excluded.replace_defaults`,
		r.Selector, string(alerts), r.Replace)
	return err
}

func (s *Store) DeleteAlertRoute(selector string) error {
	return oneRow(s.db.Exec(`DELETE FROM alert_routes WHERE selector = ?`, selector))
}
