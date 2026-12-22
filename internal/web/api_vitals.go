package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/perf"
	"eyoradar/internal/store"
)

// The lab worker (the separate pagespeed project) asks which pages to load in
// its browser, then reports their Core Web Vitals. eyoRadar only stores,
// displays and judges them: the browser never runs here. Both routes need a
// token with the "vitals" scope.

// VitalsTarget is a page the worker should measure.
type VitalsTarget struct {
	Monitor        string    `json:"monitor"`
	URL            string    `json:"url"`
	EverySeconds   int       `json:"every_s"`
	Profile        string    `json:"profile"`
	LastMeasuredAt time.Time `json:"last_measured_at,omitzero"`
	Due            bool      `json:"due"` // its interval has elapsed: measure it now
}

// VitalsResult is one lab measurement: medians over the worker's runs.
type VitalsResult struct {
	Site         string    `json:"site"` // the worker's name, "lab" when empty
	Monitor      string    `json:"monitor"`
	Profile      string    `json:"profile"` // mobile | desktop
	MeasuredAt   time.Time `json:"measured_at"`
	Runs         int       `json:"runs"`
	LCPms        int64     `json:"lcp_ms"`
	LCPSpreadMS  int64     `json:"lcp_spread_ms"`
	CLS          float64   `json:"cls"`
	FCPms        int64     `json:"fcp_ms"`
	TTFBms       int64     `json:"ttfb_ms"`
	PageBytes    int64     `json:"page_bytes"`
	Requests     int       `json:"requests"`
	ImageBytes   int64     `json:"image_bytes"`
	Images       int       `json:"images"`
	LargestImage string    `json:"largest_image"`
	LargestBytes int64     `json:"largest_bytes"`
	NoDims       int       `json:"no_dims"`
	NoDimsList   []string  `json:"no_dims_list"`
	Error        string    `json:"error"`
	TookMS       int64     `json:"took_ms"` // the worker's time on it, all runs (pagespeed 0.4+)
}

// SetVitalsObserver wires the hub's drift tracker for lab vitals.
func (s *Server) SetVitalsObserver(f func(site, profile string, m config.Monitor) error) {
	s.vitalsObs = f
}

// workerName is the polling worker: ?worker=, as it files its results. A
// worker older than pagespeed 0.4 does not say, and is "lab" — its default.
func workerName(r *http.Request) string {
	if w := strings.TrimSpace(r.URL.Query().Get("worker")); w != "" {
		return clip(w, 64)
	}
	return "lab"
}

// vitalsPages lists the pages with vitals as the assignment sees them.
func (s *Server) vitalsPages(now time.Time) ([]perf.LabPage, map[string]config.Monitor, error) {
	assigned, err := s.st.VitalsAssignments()
	if err != nil {
		return nil, nil, err
	}
	last, err := s.st.LastVitalsBySite()
	if err != nil {
		return nil, nil, err
	}
	runs, err := s.st.VitalsRunsSince(now.Add(-24 * time.Hour))
	if err != nil {
		return nil, nil, err
	}
	var pages []perf.LabPage
	mons := map[string]config.Monitor{}
	for _, m := range s.conf().Monitors {
		if m.Vitals == 0 || m.Type != "http" {
			continue
		}
		a := assigned[m.Name].Worker
		pages = append(pages, perf.LabPage{Monitor: m.Name, Every: m.Vitals.D(), Assigned: a,
			Cost: perf.MeanCost(runs[m.Name], a), LastBy: last[m.Name]})
		mons[m.Name] = m
	}
	return pages, mons, nil
}

// apiVitalsTargets answers a worker with its own pages. Every page belongs to
// one worker (perf.Assign): a new page goes to the least loaded, and a page
// moves only when its worker has been silent for perf.WorkerGone.
func (s *Server) apiVitalsTargets(w http.ResponseWriter, r *http.Request, _ store.APIToken) {
	worker, now := workerName(r), time.Now()
	s.vitalsMu.Lock()
	defer s.vitalsMu.Unlock()
	if err := s.st.TouchLabWorker(worker, now); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	pages, mons, err := s.vitalsPages(now)
	workers, err2 := s.st.ListLabWorkers()
	if err != nil || err2 != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	mine := map[string]bool{}
	for _, p := range pages {
		mine[p.Monitor] = p.Assigned == worker
	}
	for _, a := range perf.Assign(pages, workers, now) {
		if err := s.st.AssignVitals(a); err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		slog.Info("vitals page assigned", "monitor", a.Monitor, "worker", a.Worker, "reason", a.Reason)
		mine[a.Monitor] = a.Worker == worker
	}
	out := struct {
		GeneratedAt time.Time      `json:"generated_at"`
		Worker      string         `json:"worker"`
		Targets     []VitalsTarget `json:"targets"`
	}{GeneratedAt: now, Worker: worker, Targets: []VitalsTarget{}}
	for _, p := range pages {
		if !mine[p.Monitor] {
			continue
		}
		m := mons[p.Monitor]
		t := VitalsTarget{Monitor: m.Name, URL: m.URL, EverySeconds: int(p.Every.Seconds()), Profile: "mobile",
			LastMeasuredAt: p.LastBy[worker]}
		// A minute of slack: a worker polling every minute never skips a beat.
		t.Due = t.LastMeasuredAt.IsZero() || now.Sub(t.LastMeasuredAt) >= p.Every-time.Minute
		out.Targets = append(out.Targets, t)
	}
	apiJSON(w, out)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) apiVitalsResult(w http.ResponseWriter, r *http.Request, tok store.APIToken) {
	var res VitalsResult
	if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
		apiError(w, http.StatusBadRequest, "expected a JSON vitals result")
		return
	}
	m, ok := monitorNamed(s.conf(), res.Monitor)
	if !ok || m.Vitals == 0 {
		apiError(w, http.StatusNotFound, "no probe with vitals named "+res.Monitor)
		return
	}
	if res.Profile == "" {
		res.Profile = "mobile"
	}
	if res.Profile != "mobile" && res.Profile != "desktop" {
		apiError(w, http.StatusBadRequest, "profile must be mobile or desktop")
		return
	}
	site := strings.TrimSpace(res.Site)
	if site == "" {
		site = "lab"
	}
	now := time.Now()
	at := res.MeasuredAt
	if at.IsZero() || at.After(now.Add(5*time.Minute)) || at.Before(now.Add(-6*time.Hour)) {
		at = now // a clock off by hours must not rewrite history
	}
	var list []string
	for i, src := range res.NoDimsList {
		if i == 20 {
			break
		}
		list = append(list, clip(src, 300))
	}
	row := store.VitalsRow{
		Site: clip(site, 64), Monitor: m.Name, Profile: res.Profile, Time: at, Runs: res.Runs,
		LCP: time.Duration(res.LCPms) * time.Millisecond, LCPSpread: time.Duration(res.LCPSpreadMS) * time.Millisecond,
		CLS: res.CLS, FCP: time.Duration(res.FCPms) * time.Millisecond, TTFB: time.Duration(res.TTFBms) * time.Millisecond,
		PageBytes: res.PageBytes, Requests: res.Requests, ImageBytes: res.ImageBytes, Images: res.Images,
		LargestImage: clip(res.LargestImage, 500), LargestBytes: res.LargestBytes, NoDims: res.NoDims,
		NoDimsList: list, Error: clip(res.Error, 500), Took: time.Duration(max(res.TookMS, 0)) * time.Millisecond,
	}
	if err := s.st.InsertVitals(row); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	slog.Info("vitals", "token", tok.Name, "site", row.Site, "monitor", m.Name, "profile", row.Profile,
		"lcp_ms", res.LCPms, "cls", res.CLS, "page_bytes", res.PageBytes, "no_dims", res.NoDims, "error", row.Error)
	if s.vitalsObs != nil {
		if err := s.vitalsObs(row.Site, row.Profile, m); err != nil {
			slog.Error("vitals drift", "monitor", m.Name, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
