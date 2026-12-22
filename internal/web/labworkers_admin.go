package web

import (
	"fmt"
	"net/http"
	"sort"
	"time"

	"eyoradar/internal/perf"
)

// The lab workers section of /admin/perf answers "does it hold?": how much of
// each worker's hour its pages take, and which pages wait longer than they
// should. A worker past its hour does not fail — its rounds stretch and every
// page is measured later — so lateness is the signal to add a worker or to
// space the less critical pages (vitals: 4h).

type labWorkerView struct {
	Name     string
	LastSeen time.Time
	State    string // live | late | gone
	Pages    int
	Planned  int // % of its hour its pages take, from their measured cost
	Busy     int // % of the last hour spent measuring
	Level    string
	Late     int // its pages waiting more than perf.LateFactor intervals
}

type labPageView struct {
	Monitor, Worker string
	Reason          string
	Every           string
	Last            time.Time
	Gap             string // the interval it really gets (median, 24h)
	Cost            string // mean measurement time
	Late            bool
	Waiting         string
}

type labView struct {
	Workers []labWorkerView
	Pages   []labPageView
	Late    int
}

// labLevel colours a share of a worker's hour: past 75 % a slow day overruns.
func labLevel(pct int) string {
	switch {
	case pct >= 100:
		return "bad"
	case pct >= 75:
		return "degraded"
	}
	return "good"
}

func (s *Server) labView(now time.Time) (*labView, error) {
	pages, _, err := s.vitalsPages(now)
	if err != nil || len(pages) == 0 {
		return nil, err
	}
	workers, err := s.st.ListLabWorkers()
	if err != nil {
		return nil, err
	}
	runs, err := s.st.VitalsRunsSince(now.Add(-24 * time.Hour))
	if err != nil {
		return nil, err
	}
	assigned, err := s.st.VitalsAssignments()
	if err != nil {
		return nil, err
	}
	v := &labView{}
	byWorker := map[string]*labWorkerView{}
	for _, w := range workers {
		wv := &labWorkerView{Name: w.Name, LastSeen: w.LastSeen, State: "live"}
		switch age := now.Sub(w.LastSeen); {
		case age > perf.WorkerGone:
			wv.State = "gone"
		case age > perf.WorkerAlive:
			wv.State = "late"
		}
		var busy time.Duration
		for _, rs := range runs {
			for _, r := range rs {
				if r.Site == w.Name && now.Sub(r.At) <= time.Hour {
					busy += r.Took
				}
			}
		}
		wv.Busy = int(100 * busy / time.Hour)
		byWorker[w.Name] = wv
	}
	planned := map[string]float64{}
	for _, p := range pages {
		pv := labPageView{Monitor: p.Monitor, Worker: p.Assigned, Reason: assigned[p.Monitor].Reason,
			Every: fmtParamDur(p.Every), Last: p.LastBy[p.Assigned]}
		if g := perf.TypicalGap(runs[p.Monitor], p.Assigned); g > 0 {
			pv.Gap = fmtParamDur(g.Round(time.Minute))
		}
		if p.Cost > 0 {
			pv.Cost = p.Cost.Round(time.Second).String() // 15s, 3m17s
		}
		if p.Assigned != "" {
			planned[p.Assigned] += p.Load()
			if wv := byWorker[p.Assigned]; wv != nil {
				wv.Pages++
			}
		}
		if wait := now.Sub(pv.Last); p.Assigned == "" || (!pv.Last.IsZero() && wait > perf.LateFactor*p.Every) {
			pv.Late = true
			if !pv.Last.IsZero() {
				pv.Waiting = fmtParamDur(wait.Round(time.Minute))
			}
			v.Late++
			if wv := byWorker[p.Assigned]; wv != nil {
				wv.Late++
			}
		}
		v.Pages = append(v.Pages, pv)
	}
	for _, w := range workers {
		wv := byWorker[w.Name]
		wv.Planned = int(100 * planned[w.Name])
		wv.Level = labLevel(max(wv.Planned, wv.Busy))
		if wv.Late > 0 || wv.State != "live" {
			wv.Level = "bad"
		}
		v.Workers = append(v.Workers, *wv)
	}
	sort.SliceStable(v.Pages, func(i, j int) bool {
		if v.Pages[i].Late != v.Pages[j].Late {
			return v.Pages[i].Late
		}
		return v.Pages[i].Monitor < v.Pages[j].Monitor
	})
	return v, nil
}

// adminLabWorkerForget drops a retired worker: its pages go to the others at
// their next poll, without waiting perf.WorkerGone.
func (s *Server) adminLabWorkerForget(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	name := r.PostFormValue("worker")
	s.vitalsMu.Lock()
	err := s.st.DeleteLabWorker(name)
	s.vitalsMu.Unlock()
	if err != nil {
		s.renderAdminPerf(w, r, fmt.Sprintf("Could not forget worker %q.", name), nil)
		return
	}
	http.Redirect(w, r, "/admin/perf#lab", http.StatusSeeOther)
}
