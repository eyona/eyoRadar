package kuma

import (
	"database/sql"
	"math"
	"sort"
	"time"

	"eyoradar/internal/store"
)

// Kuma's heartbeat statuses. Pending is a failure that has not used up its
// retries yet; like Kuma, we count it as a failed check. Checks made during a
// maintenance window count nowhere, here as there.
const (
	down    = 0
	pending = 2
)

const day = 24 * time.Hour

// History returns what Kuma knows of a probe's past: hourly counters and
// outages. Figures over a day or more come out as Kuma counted them. On 2.x,
// where only a daily total is left past 30 days, the failures of a day are
// placed on the hours of its known outages.
func (s *Source) History(p Probe) ([]store.HourStat, []store.Incident, error) {
	outages, err := s.outages(p)
	if err != nil {
		return nil, nil, err
	}
	if !s.stats {
		hours, err := s.counters(`SELECT CAST(strftime('%s', time) AS INTEGER) / 3600 * 3600 AS h,
			SUM(status = 1), SUM(status IN (0, 2)),
			AVG(CASE WHEN status = 1 THEN ping END),
			MIN(CASE WHEN status = 1 THEN ping END), MAX(CASE WHEN status = 1 THEN ping END)
			FROM heartbeat WHERE monitor_id = ? AND time IS NOT NULL GROUP BY h ORDER BY h`, p.ID)
		return hours, outages, err
	}
	var hours []store.HourStat
	if s.hourly {
		if hours, err = s.counters(`SELECT timestamp / 3600 * 3600, up, down, ping, ping_min, ping_max
			FROM stat_hourly WHERE monitor_id = ? ORDER BY timestamp`, p.ID); err != nil {
			return nil, nil, err
		}
	}
	// ping_min and ping_max came to stat_daily after the first 2.0 betas; the
	// average stands in for them, a day's extremes say little of its hours.
	days, err := s.counters(`SELECT timestamp / 86400 * 86400, up, down, ping, ping, ping
		FROM stat_daily WHERE monitor_id = ? ORDER BY timestamp`, p.ID)
	if err != nil {
		return nil, nil, err
	}
	byDay := map[int64][]store.HourStat{}
	for _, h := range hours {
		d := h.Hour.Truncate(day).Unix()
		byDay[d] = append(byDay[d], h)
	}
	outages = clipOutages(outages, days, byDay, silence(p))
	for _, d := range days {
		hours = append(hours, spreadDay(d, byDay[d.Hour.Unix()], outages, p.created)...)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i].Hour.Before(hours[j].Hour) })
	return hours, outages, nil
}

// clipOutages keeps of each outage what was measured: it ends with the last
// period that counted a failure before the counters fall silent. A probe paused
// while down, or a Kuma stopped for months, leaves no other trace in the 2.x
// heartbeats. An outage without any counter has no known length: it is left out.
func clipOutages(outages []store.Incident, days []store.HourStat, byDay map[int64][]store.HourStat, silence time.Duration) []store.Incident {
	type period struct {
		start, end time.Time
		failed     bool
	}
	var periods []period
	for _, d := range days {
		known := byDay[d.Hour.Unix()]
		for _, h := range known {
			periods = append(periods, period{h.Hour, h.Hour.Add(time.Hour), h.OK < h.Total})
		}
		if len(known) == 0 {
			periods = append(periods, period{d.Hour, d.Hour.Add(day), d.OK < d.Total})
		}
	}
	out := make([]store.Incident, 0, len(outages))
	for _, o := range outages {
		var last time.Time
		seen := o.StartedAt
		for _, p := range periods {
			if !p.end.After(o.StartedAt) {
				continue
			}
			if !p.start.Before(o.ResolvedAt) || p.start.Sub(seen) > silence {
				break
			}
			seen = p.end
			if p.failed {
				last = p.end
			}
		}
		if last.IsZero() {
			continue
		}
		if last.Before(o.ResolvedAt) {
			o.ResolvedAt = last
		}
		out = append(out, o)
	}
	return out
}

// counters reads (unix time, up, down, average, min, max) rows.
func (s *Source) counters(query string, id int64) ([]store.HourStat, error) {
	rows, err := s.db.Query(query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.HourStat
	for rows.Next() {
		var ts, okN, downN int64
		var avg, lo, hi sql.NullFloat64
		if err := rows.Scan(&ts, &okN, &downN, &avg, &lo, &hi); err != nil {
			return nil, err
		}
		if okN+downN == 0 {
			continue // maintenance only
		}
		h := store.HourStat{Hour: time.Unix(ts, 0).UTC(), Total: okN + downN, OK: okN}
		if okN > 0 {
			h.SumMS = int64(math.Round(avg.Float64 * float64(okN)))
			h.MinMS, h.MaxMS = int64(math.Round(lo.Float64)), int64(math.Round(hi.Float64))
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// spreadDay turns a day's total into hours: what the known hours do not already
// hold goes evenly to the others, its failures first to the hours of an outage.
// The day's checks and failures are kept to the unit.
func spreadDay(d store.HourStat, known []store.HourStat, outages []store.Incident, created time.Time) []store.HourStat {
	total, okN := d.Total, d.OK
	taken := map[int64]bool{}
	for _, h := range known {
		total, okN = total-h.Total, okN-h.OK
		taken[h.Hour.Unix()] = true
	}
	if total <= 0 {
		return nil
	}
	okN = min(max(okN, 0), total)
	failed := total - okN

	type slot struct {
		at        time.Time
		n, failed int64
		outage    time.Duration
	}
	var slots []*slot
	for i := range 24 {
		at := d.Hour.Add(time.Duration(i) * time.Hour)
		if taken[at.Unix()] || !at.Add(time.Hour).After(created) {
			continue
		}
		s := &slot{at: at}
		for _, o := range outages {
			from, to := o.StartedAt, o.ResolvedAt
			if from.Before(at) {
				from = at
			}
			if end := at.Add(time.Hour); to.After(end) {
				to = end
			}
			if to.After(from) {
				s.outage += to.Sub(from)
			}
		}
		slots = append(slots, s)
	}
	if len(slots) == 0 {
		return nil
	}
	k := int64(len(slots))
	for i, s := range slots {
		s.n = (int64(i)+1)*total/k - int64(i)*total/k
	}

	worst := append([]*slot(nil), slots...)
	sort.SliceStable(worst, func(i, j int) bool { return worst[i].outage > worst[j].outage })
	left := failed
	for _, s := range worst {
		want := int64(math.Ceil(float64(s.n) * float64(s.outage) / float64(time.Hour)))
		s.failed = min(want, s.n, left)
		left -= s.failed
	}
	for left > 0 { // failures outside any outage: retries that ended well
		for _, s := range slots {
			if left > 0 && s.failed < s.n {
				s.failed++
				left--
			}
		}
	}

	var avg float64
	if d.OK > 0 {
		avg = float64(d.SumMS) / float64(d.OK)
	}
	var out []store.HourStat
	for _, s := range slots {
		if s.n == 0 {
			continue
		}
		h := store.HourStat{Hour: s.at, Total: s.n, OK: s.n - s.failed}
		if h.OK > 0 {
			h.SumMS = int64(math.Round(avg * float64(h.OK)))
			h.MinMS, h.MaxMS = d.MinMS, d.MaxMS
		}
		out = append(out, h)
	}
	return out
}

// silence is how long a probe may go unmeasured before nothing is known of it.
func silence(p Probe) time.Duration {
	return max(5*p.Monitor.Interval.D(), 10*time.Minute)
}

// outages pairs the status changes ("important" heartbeats, which both versions
// keep) into closed incidents.
func (s *Source) outages(p Probe) ([]store.Incident, error) {
	var last sql.NullString
	if err := s.db.QueryRow(`SELECT CAST(MAX(time) AS TEXT) FROM heartbeat WHERE monitor_id = ?`, p.ID).Scan(&last); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT status, COALESCE(msg, ''), CAST(time AS TEXT), COALESCE(duration, 0)
		FROM heartbeat WHERE monitor_id = ? AND important = 1 AND time IS NOT NULL ORDER BY time, id`, p.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Incident
	var open *store.Incident
	closeAt := func(t time.Time) {
		if t.After(open.StartedAt) {
			open.ResolvedAt = t
			out = append(out, *open)
		}
		open = nil
	}
	quiet := silence(p)
	for rows.Next() {
		var status, duration int64
		var msg, at string
		if err := rows.Scan(&status, &msg, &at, &duration); err != nil {
			return nil, err
		}
		t, err := parseTime(at)
		if err != nil {
			return nil, err
		}
		switch {
		case status == down && open == nil:
			open = &store.Incident{StartedAt: t, Reason: msg}
		case status != down && status != pending && open != nil:
			// On 1.x, duration is the time since the previous heartbeat. A long silence
			// (probe paused, Kuma stopped) is not an outage anyone measured:
			// the incident then ends where it was last seen.
			if d := time.Duration(duration) * time.Second; d > quiet {
				t = t.Add(-d)
			}
			closeAt(t)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if open != nil && last.Valid { // still down: eyoRadar will open its own
		t, err := parseTime(last.String)
		if err != nil {
			return nil, err
		}
		closeAt(t)
	}
	return out, nil
}
