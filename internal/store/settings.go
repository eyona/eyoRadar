package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// Settings holds the managed global settings (everything that is not node
// identity). Durations are kept as unit strings (e.g. "30s") so the config
// package parses them the same way it parses the YAML file.
type Settings struct {
	SiteTitle               string
	Description             string // shown under the title on public pages
	Consolidation           string
	DefaultInterval         string
	DefaultTimeout          string
	DefaultFailureThreshold int
	DefaultRetries          int
	DefaultRealert          string
	DefaultAlerts           []string
	AutoServiceByName       bool   // auto-consolidate same-named probes across sites
	ResultsRetention        string // how long to keep raw check results (stats); empty = node default
	IncidentsRetention      string // how long to keep resolved incidents (alerts); empty = node default
	// SuccessRetention trims raw ok=1 rows earlier than ResultsRetention: past a
	// few weeks they serve no view (wide windows read the rollup, the errors
	// table reads failures) while making up nearly all of the database. Raw
	// failures — the SLA evidence — always live the full ResultsRetention.
	// Empty = no split (successes follow ResultsRetention).
	SuccessRetention string
}

// GetSettings returns the managed settings row; ok is false on first run
// (no row yet), signalling the caller to seed it from the YAML file.
func (s *Store) GetSettings() (set Settings, ok bool, err error) {
	var alertsJSON string
	var autoSvc int
	err = s.db.QueryRow(`SELECT site_title, consolidation, default_interval, default_timeout,
		default_failure_threshold, default_realert, default_alerts, auto_service_by_name,
		results_retention, incidents_retention, default_retries, description, success_retention
		FROM settings WHERE id = 1`).
		Scan(&set.SiteTitle, &set.Consolidation, &set.DefaultInterval, &set.DefaultTimeout,
			&set.DefaultFailureThreshold, &set.DefaultRealert, &alertsJSON, &autoSvc,
			&set.ResultsRetention, &set.IncidentsRetention, &set.DefaultRetries, &set.Description,
			&set.SuccessRetention)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, false, nil
	}
	if err != nil {
		return Settings{}, false, err
	}
	if alertsJSON != "" {
		if err := json.Unmarshal([]byte(alertsJSON), &set.DefaultAlerts); err != nil {
			return Settings{}, false, err
		}
	}
	set.AutoServiceByName = autoSvc == 1
	return set, true, nil
}

// SaveSettings upserts the single managed-settings row.
func (s *Store) SaveSettings(set Settings) error {
	alertsJSON, err := json.Marshal(set.DefaultAlerts)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings
		(id, site_title, consolidation, default_interval, default_timeout,
		 default_failure_threshold, default_realert, default_alerts, auto_service_by_name,
		 results_retention, incidents_retention, default_retries, description, success_retention)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET site_title = excluded.site_title,
			consolidation = excluded.consolidation, default_interval = excluded.default_interval,
			default_timeout = excluded.default_timeout,
			default_failure_threshold = excluded.default_failure_threshold,
			default_realert = excluded.default_realert, default_alerts = excluded.default_alerts,
			auto_service_by_name = excluded.auto_service_by_name,
			results_retention = excluded.results_retention,
			incidents_retention = excluded.incidents_retention,
			default_retries = excluded.default_retries,
			description = excluded.description,
			success_retention = excluded.success_retention`,
		set.SiteTitle, set.Consolidation, set.DefaultInterval, set.DefaultTimeout,
		set.DefaultFailureThreshold, set.DefaultRealert, string(alertsJSON), boolToInt(set.AutoServiceByName),
		set.ResultsRetention, set.IncidentsRetention, set.DefaultRetries, set.Description,
		set.SuccessRetention)
	return err
}
