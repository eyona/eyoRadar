package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/store"
)

// The chart placeholder carries its data as JSON that charts.js reads back:
// series as [Unix ms, value], failed checks as events, and nothing that could
// close the script element early.
func TestLatencyChartSpec(t *testing.T) {
	end := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	start := end.Add(-time.Hour)
	sites := []SiteDetail{{
		Site: "paris", Color: "#5794f2",
		Series:   []store.LatencyPoint{{T: start.Add(10 * time.Minute), MS: 120}, {T: start.Add(20 * time.Minute), MS: 140}},
		Failures: []store.ResultRow{{Time: start.Add(30 * time.Minute), Message: "</script><b>refused"}, {Time: start.Add(-time.Minute), Message: "before the window"}},
	}}
	out := string(latencyChart(sites, start, end))
	if strings.Count(out, "</script>") != 1 {
		t.Fatalf("data must not close the script element:\n%s", out)
	}
	raw := out[strings.Index(out, `json">`)+len(`json">`) : strings.Index(out, "</script>")]
	var c chartSpec
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("spec is not JSON: %v\n%s", err, raw)
	}
	if c.ID != "latency" || c.Start != start.UnixMilli() || c.End != end.UnixMilli() || c.Height == 0 {
		t.Errorf("spec header = %+v", c)
	}
	if len(c.Series) != 1 || len(c.Series[0].Points) != 2 || c.Series[0].Points[1] != [2]float64{float64(start.Add(20 * time.Minute).UnixMilli()), 140} {
		t.Errorf("series = %+v", c.Series)
	}
	if len(c.Events) != 1 || c.Events[0].Label != "failed: </script><b>refused" {
		t.Errorf("events = %+v, want the one failure inside the window", c.Events)
	}
}

func TestLatencyChartEmpty(t *testing.T) {
	end := time.Now()
	if got := latencyChart([]SiteDetail{{Site: "paris"}}, end.Add(-time.Hour), end); got != "" {
		t.Errorf("no data should draw no chart, got %q", got)
	}
}
