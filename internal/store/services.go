package store

import (
	"database/sql"
	"time"
)

// Service is a logical target grouping probe members across sites.
type Service struct {
	ID      int64
	Name    string
	Title   string
	Created time.Time
}

// Target is a (site, monitor) pair — a probe at a site.
type Target struct {
	Site    string
	Monitor string
}

func (s *Store) CreateService(name, title string) error {
	_, err := s.db.Exec(`INSERT INTO services (name, title, created_at) VALUES (?, ?, ?)`,
		name, title, time.Now().UnixMilli())
	return err
}

func (s *Store) ListServices() ([]Service, error) {
	rows, err := s.db.Query(`SELECT id, name, title, created_at FROM services ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		var sv Service
		var created int64
		if err := rows.Scan(&sv.ID, &sv.Name, &sv.Title, &created); err != nil {
			return nil, err
		}
		sv.Created = time.UnixMilli(created)
		out = append(out, sv)
	}
	return out, rows.Err()
}

func (s *Store) GetService(name string) (Service, error) {
	var sv Service
	var created int64
	err := s.db.QueryRow(`SELECT id, name, title, created_at FROM services WHERE name = ?`, name).
		Scan(&sv.ID, &sv.Name, &sv.Title, &created)
	if err == sql.ErrNoRows {
		return Service{}, ErrNotFound
	}
	if err != nil {
		return Service{}, err
	}
	sv.Created = time.UnixMilli(created)
	return sv, nil
}

func (s *Store) DeleteService(name string) error {
	return oneRow(s.db.Exec(`DELETE FROM services WHERE name = ?`, name))
}

// AddServiceMember appends a (site, monitor) member to a service (idempotent).
func (s *Store) AddServiceMember(serviceID int64, site, monitor string) error {
	_, err := s.db.Exec(`INSERT INTO service_members (service_id, site, monitor, position)
		VALUES (?, ?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM service_members WHERE service_id = ?))
		ON CONFLICT(service_id, site, monitor) DO NOTHING`, serviceID, site, monitor, serviceID)
	return err
}

func (s *Store) RemoveServiceMember(serviceID int64, site, monitor string) error {
	_, err := s.db.Exec(`DELETE FROM service_members WHERE service_id = ? AND site = ? AND monitor = ?`,
		serviceID, site, monitor)
	return err
}

// ServiceMembers returns a service's members in display order.
func (s *Store) ServiceMembers(serviceID int64) ([]Target, error) {
	rows, err := s.db.Query(`SELECT site, monitor FROM service_members WHERE service_id = ? ORDER BY position, site, monitor`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		if err := rows.Scan(&t.Site, &t.Monitor); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ResultTargets returns the distinct (site, monitor) pairs seen in results —
// the probes available to attach to a service, across the local site and every
// polled agent.
func (s *Store) ResultTargets() ([]Target, error) {
	rows, err := s.db.Query(`SELECT DISTINCT site, monitor FROM results ORDER BY site, monitor`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		if err := rows.Scan(&t.Site, &t.Monitor); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// --- status page ↔ service membership ---

func (s *Store) AddPageService(pageID int64, service string) error {
	_, err := s.db.Exec(`INSERT INTO status_page_services (page_id, service, position)
		VALUES (?, ?, (SELECT COALESCE(MAX(position), 0) + 1 FROM status_page_services WHERE page_id = ?))
		ON CONFLICT(page_id, service) DO NOTHING`, pageID, service, pageID)
	return err
}

func (s *Store) RemovePageService(pageID int64, service string) error {
	_, err := s.db.Exec(`DELETE FROM status_page_services WHERE page_id = ? AND service = ?`, pageID, service)
	return err
}

func (s *Store) PageServices(pageID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT service FROM status_page_services WHERE page_id = ? ORDER BY position, service`, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var svc string
		if err := rows.Scan(&svc); err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}
