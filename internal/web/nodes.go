package web

import (
	"fmt"
	"net/http"
	"time"
)

type nodeDetailData struct {
	Title    string
	Nav      Nav
	Site     string
	Local    bool
	Monitors []MonitorView
}

// nodePage lists the probes a node has reported, with the access time (latency)
// and uptime measured from that node — for a remote agent, as ingested by this
// hub over the poll.
func (s *Server) nodePage(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	known := false
	for _, si := range s.siteList() {
		if si.name == site {
			known = true
			break
		}
	}
	if !known {
		http.NotFound(w, r)
		return
	}

	d := nodeDetailData{
		Title: site + " — " + s.conf().SiteTitle,
		Nav:   s.navFor(r),
		Site:  site,
		Local: site == s.conf().Site,
	}
	mons, err := s.st.SiteMonitors(site)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	si := s.siteInfoFor(site)
	sc := requestScope(r)
	for _, name := range mons {
		if !sc.monitor(s.conf(), name) {
			continue
		}
		st, last, has := s.siteStatus(si, name)
		mv := MonitorView{Name: name, Status: st, Latency: "—", Uptime24h: "—"}
		if has {
			mv.Latency = fmtLatency(last.Latency)
		}
		if up, count, err := s.st.UptimeSince(site, name, time.Now().Add(-24*time.Hour)); err == nil && count > 0 {
			mv.Uptime24h = fmt.Sprintf("%.2f%%", up*100)
		}
		d.Monitors = append(d.Monitors, mv)
	}
	s.render(w, s.nodeTmpl, "layout", d)
}
