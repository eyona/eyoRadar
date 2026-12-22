package store

import (
	"strings"
	"time"

	"eyoradar/internal/config"
)

// ConsolidatedUptime answers "was the service available?" rather than "was it
// reachable from this node?" for one window. hours is the number of hour
// buckets that held data; 0 means the window holds no data at all (the page
// shows "—" rather than 0%).
func (s *Store) ConsolidatedUptime(members []Target, since time.Time, policy string) (ratio float64, hours int, err error) {
	ratios, hoursN, err := s.ConsolidatedUptimes(members, []time.Time{since}, policy)
	if err != nil {
		return 0, 0, err
	}
	return ratios[0], hoursN[0], nil
}

// ConsolidatedUptimes computes the consolidated availability for several
// windows in one rollup scan — the service page asks for 24h/30d/1y, whose
// windows nest, so one query bounded by the earliest cutoff serves them all.
//
// For each hour of a window it takes every member's success ratio and combines
// them with the SAME policy that decides the live badge (all-up / any-up /
// quorum, via config.ConsolidateRatios), then averages over the hours — so the
// figure and the badge can never tell different stories. Hours are weighted
// equally (an hour is an hour) and an hour where no member measured is skipped.
//
// A window's start is rounded UP to the next hour boundary: including the
// partial first bucket would fold pre-window minutes into the figure and let
// the consolidated number contradict the members' exact-window numbers shown
// on the same page.
func (s *Store) ConsolidatedUptimes(members []Target, sinces []time.Time, policy string) ([]float64, []int, error) {
	ratios := make([]float64, len(sinces))
	hours := make([]int, len(sinces))
	if len(members) == 0 || len(sinces) == 0 {
		return ratios, hours, nil
	}
	cutoffs := make([]int64, len(sinces))
	for i, since := range sinces {
		cutoffs[i] = ((since.UnixMilli() + hourMs - 1) / hourMs) * hourMs
	}
	earliest := cutoffs[0]
	for _, c := range cutoffs[1:] {
		if c < earliest {
			earliest = c
		}
	}
	// One query for every member; the rollup keeps this cheap over a year.
	var conds []string
	args := []any{earliest}
	for _, m := range members {
		conds = append(conds, "(site = ? AND monitor = ?)")
		args = append(args, m.Site, m.Monitor)
	}
	rows, err := s.db.Query(`SELECT bucket, ok_count, total FROM stats_hourly
		WHERE bucket >= ? AND (`+strings.Join(conds, " OR ")+`)
		ORDER BY bucket`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	perHour := map[int64][]float64{}
	for rows.Next() {
		var bucket, okCount, total int64
		if err := rows.Scan(&bucket, &okCount, &total); err != nil {
			return nil, nil, err
		}
		if total > 0 {
			perHour[bucket] = append(perHour[bucket], float64(okCount)/float64(total))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	combined := make(map[int64]float64, len(perHour))
	for bucket, rs := range perHour {
		combined[bucket] = config.ConsolidateRatios(policy, rs)
	}
	for i, cutoff := range cutoffs {
		var sum float64
		n := 0
		for bucket, ratio := range combined {
			if bucket >= cutoff {
				sum += ratio
				n++
			}
		}
		if n > 0 {
			ratios[i] = sum / float64(n)
		}
		hours[i] = n
	}
	return ratios, hours, nil
}
