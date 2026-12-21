package metrics

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

// hist builds a histogram from bucket index to count.
func hist(counts map[int]int) []int {
	h := make([]int, len(LatencyBoundsMS))
	for i, n := range counts {
		h[i] = n
	}
	return h
}

func TestAggregate(t *testing.T) {
	from := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	to := from.Add(3 * time.Minute)
	minute := func(offset, total, errors int, latency []int) Minute {
		return Minute{Minute: MinuteKey(from.Add(time.Duration(offset) * time.Minute)), Total: total, Errors: errors, Latency: latency}
	}
	inside := []Minute{
		minute(0, 4, 1, hist(map[int]int{0: 3, 11: 1})),
		minute(1, 2, 2, nil), // events without latency
		minute(2, 2, 0, hist(map[int]int{0: 1, 3: 1})),
	}
	outside := []Minute{
		minute(-1, 100, 100, hist(map[int]int{5: 100})),
		minute(3, 100, 100, hist(map[int]int{5: 100})), // to is excluded
		{Minute: "not-a-minute", Total: 100},
	}
	want := Window{Total: 8, Errors: 3, ErrorRate: 0.375, Latency: hist(map[int]int{0: 4, 3: 1, 11: 1}), LatencyCount: 6}
	empty := Window{Latency: hist(nil)}

	tests := []struct {
		name    string
		minutes []Minute
		want    Window
	}{
		{"no minutes", nil, empty},
		{"only outside the range", outside, empty},
		{"sums the range", append(slices.Clone(inside), outside...), want},
	}
	for _, tt := range tests {
		if got := Aggregate(tt.minutes, from, to); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}

	// Out-of-order arrival: any order of the minutes gives the same window.
	all := append(slices.Clone(inside), outside...)
	for range 50 {
		rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		if got := Aggregate(all, from, to); !reflect.DeepEqual(got, want) {
			t.Fatalf("shuffled %+v: got %+v, want %+v", all, got, want)
		}
	}
}

func TestP95(t *testing.T) {
	tests := []struct {
		name string
		hist []int
		ms   int
		ok   bool
	}{
		{"nil", nil, 0, false},
		{"empty", hist(nil), 0, false},
		{"one event", hist(map[int]int{2: 1}), 100, true},
		{"all in one bucket", hist(map[int]int{4: 1000}), 300, true},
		{"exactly 95 percent below", hist(map[int]int{0: 95, 9: 5}), 25, true},
		{"just under 95 percent below", hist(map[int]int{0: 94, 9: 6}), 5000, true},
		{"exact rank with 20 events", hist(map[int]int{1: 19, 7: 1}), 50, true},
		{"rank rounds up", hist(map[int]int{1: 19, 7: 2}), 1000, true},
		{"infinite bucket", hist(map[int]int{0: 1, 11: 9}), 10000, true},
		{"last finite bucket", hist(map[int]int{10: 1}), 10000, true},
	}
	for _, tt := range tests {
		if ms, ok := P95(tt.hist); ms != tt.ms || ok != tt.ok {
			t.Errorf("%s: P95 = %d, %v, want %d, %v", tt.name, ms, ok, tt.ms, tt.ok)
		}
	}
}

func TestPercentileRange(t *testing.T) {
	h := hist(map[int]int{0: 1, 3: 1})
	for pct, want := range map[int]int{1: 25, 50: 25, 51: 200, 100: 200} {
		if ms, ok := Percentile(h, pct); !ok || ms != want {
			t.Errorf("Percentile(%d) = %d, %v, want %d", pct, ms, ok, want)
		}
	}
	for _, pct := range []int{0, 101} {
		if _, ok := Percentile(h, pct); ok {
			t.Errorf("Percentile(%d) is ok", pct)
		}
	}
}

func TestInactivity(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		lastSeen time.Time
		idle     time.Duration
		ok       bool
	}{
		{"never seen", time.Time{}, 0, false},
		{"past", now.Add(-time.Hour), time.Hour, true},
		{"now", now, 0, true},
		{"future", now.Add(time.Minute), 0, true},
	}
	for _, tt := range tests {
		if idle, ok := Inactivity(tt.lastSeen, now); idle != tt.idle || ok != tt.ok {
			t.Errorf("%s: got %s, %v, want %s, %v", tt.name, idle, ok, tt.idle, tt.ok)
		}
	}
}
