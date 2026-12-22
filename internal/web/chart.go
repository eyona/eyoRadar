package web

import (
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"strconv"
	"time"
)

// Charts are drawn in the browser by static/charts.js, at the size they are
// shown: the server only sends the data. A server-side SVG scaled to the page
// width grew with the screen, and could not show the values under the pointer.

// chartSpec is one time-series chart, as charts.js reads it.
type chartSpec struct {
	ID     string `json:"id"`              // stable across refreshes: keeps hidden series and the hover
	Label  string `json:"label"`           // accessible name
	Kind   string `json:"kind"`            // "line", or "stack" (areas summed bottom-up, series order)
	Unit   string `json:"unit"`            // "ms"
	Start  int64  `json:"start"`           // window, Unix ms
	End    int64  `json:"end"`             //
	Height int    `json:"height"`          // plot height in px
	Legend string `json:"legend"`          // "calcs" (mean, max, last per series) or "none"
	Marks  bool   `json:"marks,omitempty"` // a dot per point: sparse series
	// MinMax keeps the y axis tall enough for a threshold that matters even
	// when the data stays well under it.
	MinMax     float64           `json:"minMax,omitempty"`
	Series     []chartSeries     `json:"series"`
	Thresholds []chartThreshold  `json:"thresholds,omitempty"`
	Notes      map[string]string `json:"notes,omitempty"` // extra tooltip line, by point time (Unix ms)
	// Events are instants drawn as ticks on the time axis — failed checks on
	// the latency chart, which has no value to plot for them.
	Events []chartEvent `json:"events,omitempty"`
}

type chartEvent struct {
	T     int64  `json:"t"`
	Color string `json:"color"`
	Label string `json:"label"`
}

type chartSeries struct {
	Name   string       `json:"name"`
	Color  string       `json:"color"`
	Points [][2]float64 `json:"points"` // [Unix ms, value]
}

type chartThreshold struct {
	Value float64 `json:"value"`
	Color string  `json:"color"`
	Label string  `json:"label"`
}

func (c *chartSpec) note(t time.Time, s string) {
	if c.Notes == nil {
		c.Notes = map[string]string{}
	}
	c.Notes[strconv.FormatInt(t.UnixMilli(), 10)] = s
}

// html renders the chart's placeholder: charts.js finds it, reads the JSON and
// draws. json.Marshal escapes <, > and &, so the data cannot close the script.
func (c chartSpec) html() template.HTML {
	data, err := json.Marshal(c)
	if err != nil {
		slog.Error("chart spec", "id", c.ID, "error", err)
		return ""
	}
	return template.HTML(fmt.Sprintf(
		`<figure class="tchart" role="img" aria-label="%s" style="--h:%dpx"><script type="application/json">%s</script></figure>`,
		htmlEsc(c.Label), c.Height, data))
}

func unixMs(t time.Time) float64 { return float64(t.UnixMilli()) }
