// Package hub polls remote eyoRadar agents and feeds their results into the
// local pipeline, tagged with each agent's site. A poller is just another
// producer on the shared results channel — no second writer, no broker.
package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"strings"
	"time"

	"eyoradar/internal/api"
	"eyoradar/internal/check"
	"eyoradar/internal/config"
)

// maxPayloadBytes caps a decoded agent response, so a compromised agent can't
// OOM the hub with an unbounded body.
const maxPayloadBytes = 8 << 20 // 8 MiB

// Reaper is called after each successful poll with the set of monitors the
// agent currently reports, so the hub can drop data for monitors the agent no
// longer monitors (disabled or deleted there) instead of showing them down
// forever. nil disables reaping.
type Reaper func(site string, present map[string]struct{})

// Poller fetches one agent's /api/results on an interval and forwards each new
// result on the pipeline channel, tagged with the agent's site.
type Poller struct {
	site     string
	url      string // base URL, /api/results is appended
	token    string
	interval time.Duration
	client   *http.Client
	reap     Reaper

	// lastSeen dedups: an agent returns its latest result each poll, so we
	// forward a (monitor) only when its checked_at advances. lastTiming does the
	// same for timing samples (the store also ignores an exact duplicate).
	lastSeen   map[string]time.Time
	lastTiming map[string]time.Time
}

// SetReaper wires the reconcile callback (see Reaper).
func (p *Poller) SetReaper(r Reaper) { p.reap = r }

// NewPoller builds a poller for one configured agent.
func NewPoller(a config.Agent) *Poller {
	return &Poller{
		site:       a.Site,
		url:        strings.TrimRight(a.URL, "/") + "/api/results",
		token:      a.Token,
		interval:   a.PollInterval.D(),
		client:     &http.Client{},
		lastSeen:   map[string]time.Time{},
		lastTiming: map[string]time.Time{},
	}
}

// fetch retrieves and decodes the agent payload.
func (p *Poller) fetch(ctx context.Context) (*api.Payload, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// Cap the decode: a compromised or misconfigured agent must not be able to
	// stream an unbounded body and exhaust the hub's memory.
	var payload api.Payload
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPayloadBytes)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decoding payload: %w", err)
	}
	return &payload, nil
}

// collect turns a payload into the results not yet ingested, advancing lastSeen.
func (p *Poller) collect(payload *api.Payload) []check.Result {
	var out []check.Result
	for _, r := range payload.Results {
		if last, ok := p.lastSeen[r.Monitor]; ok && !r.CheckedAt.After(last) {
			continue // already ingested this (or an older) sample
		}
		p.lastSeen[r.Monitor] = r.CheckedAt
		out = append(out, check.Result{
			Site:    p.site,
			Monitor: r.Monitor,
			Time:    r.CheckedAt,
			OK:      r.OK,
			Warning: r.Warning,
			Latency: time.Duration(r.LatencyMS) * time.Millisecond,
			Message: r.Message,
		})
	}
	us := func(v int64) time.Duration { return time.Duration(v) * time.Microsecond }
	for _, t := range payload.Timings {
		if last, ok := p.lastTiming[t.Monitor]; ok && !t.MeasuredAt.After(last) {
			continue
		}
		p.lastTiming[t.Monitor] = t.MeasuredAt
		out = append(out, check.Result{
			Site: p.site, Monitor: t.Monitor, Time: t.MeasuredAt,
			Timing: &check.Timing{
				DNS: us(t.DNSUS), Connect: us(t.ConnectUS), TLS: us(t.TLSUS), Server: us(t.ServerUS),
				Transfer: us(t.TransferUS), Total: us(t.TotalUS),
				Status: t.Status, Proto: t.Proto, Bytes: t.Bytes, Redirects: t.Redirects,
				Cache: t.Cache, Error: t.Error,
			},
		})
	}
	return out
}

// Run polls until ctx is cancelled, forwarding new results on out. A poll error
// is logged and retried at the next tick; an unreachable agent never takes the
// rest of the pipeline down (its site simply goes stale in the UI).
func (p *Poller) Run(ctx context.Context, out chan<- check.Result) {
	// Small startup jitter so many pollers don't stampede a hub restart.
	jitter := time.Duration(rand.Int63n(int64(p.interval/10) + 1))
	select {
	case <-time.After(jitter):
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		p.poll(ctx, out)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (p *Poller) poll(ctx context.Context, out chan<- check.Result) {
	cctx, cancel := context.WithTimeout(ctx, p.interval)
	defer cancel()
	payload, err := p.fetch(cctx)
	if err != nil {
		slog.Error("polling agent", "site", p.site, "url", p.url, "error", err)
		return
	}
	if p.reap != nil {
		present := make(map[string]struct{}, len(payload.Results))
		for _, r := range payload.Results {
			present[r.Monitor] = struct{}{}
		}
		p.reap(p.site, present)
	}
	for _, r := range p.collect(payload) {
		select {
		case out <- r:
		case <-ctx.Done():
			return
		}
	}
}
