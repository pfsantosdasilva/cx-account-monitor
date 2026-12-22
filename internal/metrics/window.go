package metrics

import "time"

// Window is what one account did in a range of minutes.
type Window struct {
	Total     int     `json:"total"`
	Errors    int     `json:"errors"`
	ErrorRate float64 `json:"error_rate"` // Errors / Total; 0 without events
	// Latency is the merged histogram, in the order of LatencyBoundsMS.
	Latency []int `json:"latency"`
	// LatencyCount is how many events carried a latency.
	LatencyCount int `json:"latency_count"`
}

// Aggregate sums the minutes that start in [from, to). Every field is a sum, so
// the order of the minutes, and of the events behind them, does not matter. A
// minute whose key does not parse is ignored.
func Aggregate(minutes []Minute, from, to time.Time) Window {
	w := Window{Latency: make([]int, len(LatencyBoundsMS))}
	for _, m := range minutes {
		at, err := time.Parse(MinuteLayout, m.Minute)
		if err != nil || at.Before(from) || !at.Before(to) {
			continue
		}
		w.Total += m.Total
		w.Errors += m.Errors
		for i := range min(len(m.Latency), len(w.Latency)) {
			w.Latency[i] += m.Latency[i]
			w.LatencyCount += m.Latency[i]
		}
	}
	if w.Total > 0 {
		w.ErrorRate = float64(w.Errors) / float64(w.Total)
	}
	return w
}

// P95 is the 95th percentile latency of a histogram; see Percentile.
func P95(hist []int) (ms int, ok bool) { return Percentile(hist, 95) }

// Percentile is the nearest-rank pct-th percentile (1 to 100) of a histogram in
// the order of LatencyBoundsMS: the upper bound of the first bucket where the
// cumulative count reaches ceil(pct/100 * n). The real value is inside that
// bucket, so the error is at most its width. The +Inf bucket has no upper
// bound: it gives the last finite one (10000), which then means ">= 10 s".
// ok is false for an empty histogram or a pct out of range.
func Percentile(hist []int, pct int) (ms int, ok bool) {
	hist = hist[:min(len(hist), len(LatencyBoundsMS))]
	n := 0
	for _, c := range hist {
		n += c
	}
	if n <= 0 || pct < 1 || pct > 100 {
		return 0, false
	}
	// Integer arithmetic: a float product can land just above a whole rank.
	rank := (pct*n + 99) / 100
	lastFinite := len(LatencyBoundsMS) - 2
	seen := 0
	for i, c := range hist {
		if seen += c; seen >= rank {
			return LatencyBoundsMS[min(i, lastFinite)], true
		}
	}
	return 0, false // unreachable: rank <= n
}

// Inactivity is how long ago the account was last seen, 0 if lastSeen is in the
// future (the clock of a sender may run ahead). ok is false for a zero
// lastSeen: an account never seen has no inactivity to measure.
func Inactivity(lastSeen, now time.Time) (idle time.Duration, ok bool) {
	if lastSeen.IsZero() {
		return 0, false
	}
	return max(now.Sub(lastSeen), 0), true
}
