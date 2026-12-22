// Package api defines the JSON contract exchanged between a hub and its agents
// over GET /api/results. It is deliberately tiny and stable: an agent serializes
// its latest per-monitor results, a hub decodes and ingests them.
package api

import "time"

// Result is one monitor's most recent check as reported by an agent.
type Result struct {
	Monitor   string    `json:"monitor"`
	CheckedAt time.Time `json:"checked_at"`
	OK        bool      `json:"ok"`
	// Warning: ok result carrying a condition worth surfacing (cert nearing
	// expiry). omitempty keeps the wire format identical for older agents,
	// which simply never set it.
	Warning   bool   `json:"warning,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message"`
}

// Timing is one monitor's most recent web-performance measurement (http probes
// with `timings`). Durations are in microseconds.
type Timing struct {
	Monitor    string    `json:"monitor"`
	MeasuredAt time.Time `json:"measured_at"`
	Status     int       `json:"status"`
	Proto      string    `json:"proto,omitempty"`
	DNSUS      int64     `json:"dns_us"`
	ConnectUS  int64     `json:"connect_us"`
	TLSUS      int64     `json:"tls_us"`
	ServerUS   int64     `json:"server_us"`
	TransferUS int64     `json:"transfer_us"`
	TotalUS    int64     `json:"total_us"`
	Bytes      int64     `json:"bytes"`
	Redirects  int       `json:"redirects,omitempty"`
	Cache      string    `json:"cache,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Payload is the full response body of GET /api/results.
type Payload struct {
	Site        string    `json:"site"`
	GeneratedAt time.Time `json:"generated_at"`
	Results     []Result  `json:"results"`
	// Timings: omitempty, and ignored by an older hub's decoder, so the wire
	// format stays compatible both ways.
	Timings []Timing `json:"timings,omitempty"`
}

// ProbeDef is one probe a master has assigned to an agent, sent cleaned (only
// deployable types; no credentials).
type ProbeDef struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Group string `json:"group"`
	YAML  string `json:"yaml"` // the probe's own document, ready to store
}

// ProbeSet is the response body of GET /api/assigned: the probes a master wants
// this agent (identified by its bearer token) to run, in addition to its own.
// The agent reconciles its managed set to exactly this list.
type ProbeSet struct {
	Site   string     `json:"site"`
	Probes []ProbeDef `json:"probes"`
}
