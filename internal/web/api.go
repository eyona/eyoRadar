package web

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"time"

	"eyoradar/internal/api"
)

// resultsAPI serves GET /api/results for hubs to poll. It is mounted only when
// agent_token is configured, and every request must carry the matching bearer
// token. The body is this instance's latest result per local monitor.
func (s *Server) resultsAPI(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.conf().AgentToken)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	payload := api.Payload{Site: s.conf().Site, GeneratedAt: time.Now()}
	for _, m := range s.conf().Monitors {
		last, ok, err := s.st.LatestResult(s.conf().Site, m.Name)
		if err != nil || !ok {
			continue // no sample yet
		}
		payload.Results = append(payload.Results, api.Result{
			Monitor:   m.Name,
			CheckedAt: last.Time,
			OK:        last.OK,
			Warning:   last.Warning,
			LatencyMS: last.Latency.Milliseconds(),
			Message:   last.Message,
		})
	}
	for _, m := range s.conf().Monitors {
		if m.Timings == 0 {
			continue
		}
		t, ok, err := s.st.LatestTiming(s.conf().Site, m.Name)
		if err != nil || !ok {
			continue
		}
		us := func(d time.Duration) int64 { return d.Microseconds() }
		payload.Timings = append(payload.Timings, api.Timing{
			Monitor: m.Name, MeasuredAt: t.Time, Status: t.Status, Proto: t.Proto,
			DNSUS: us(t.DNS), ConnectUS: us(t.Connect), TLSUS: us(t.TLS), ServerUS: us(t.Server),
			TransferUS: us(t.Transfer), TotalUS: us(t.Total),
			Bytes: t.Bytes, Redirects: t.Redirects, Cache: t.Cache, Error: t.Error,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(payload)
}
