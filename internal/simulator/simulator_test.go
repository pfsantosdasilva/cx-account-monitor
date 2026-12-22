package simulator

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

var end = time.Date(2026, 1, 2, 3, 30, 0, 0, time.UTC)

func config(s Scenario, run string, perMinute int) Config {
	return Config{Scenario: s, RunID: run, Prefix: "acct-test-", Accounts: 3, PerMinute: perMinute}
}

// traffic is the events of the last n complete minutes before end.
func traffic(c Config, n int) []telemetry.Event {
	var events []telemetry.Event
	for i := n; i > 0; i-- {
		events = append(events, c.Minute(end.Add(-time.Duration(i)*time.Minute))...)
	}
	return events
}

func TestDeterminism(t *testing.T) {
	a := traffic(config(Normal, "run-a", 30), 3)
	if !reflect.DeepEqual(a, traffic(config(Normal, "run-a", 30), 3)) {
		t.Fatal("same inputs gave other events")
	}
	ids := map[string]bool{}
	for _, e := range a {
		ids[e.EventID] = true
	}
	for _, e := range traffic(config(Normal, "run-b", 30), 3) {
		if ids[e.EventID] {
			t.Fatalf("id %s repeated in another run", e.EventID)
		}
	}
}

func TestEventsAreValid(t *testing.T) {
	for seed := range 50 {
		for _, s := range []Scenario{Normal, Spike, Silent, Load} {
			c := config(s, fmt.Sprintf("seed-%d", seed), 1+seed)
			c.AnomalyFrom = end.Add(-2 * time.Minute)
			ids := map[string]bool{}
			for i, minute := range []time.Time{end.Add(-3 * time.Minute), end.Add(-time.Minute)} {
				events := c.Minute(minute.Add(17 * time.Second))
				var previous time.Time
				for _, e := range events {
					if err := e.Validate(end); err != nil {
						t.Fatalf("%s: %v: %+v", s, err, e)
					}
					at, _ := e.Time()
					if at.Before(minute) || !at.Before(minute.Add(time.Minute)) || at.Before(previous) {
						t.Fatalf("%s %d: %s out of its minute or order", s, i, e.OccurredAt)
					}
					previous = at
					if ids[e.EventID] {
						t.Fatalf("duplicate id %s", e.EventID)
					}
					ids[e.EventID] = true
				}
			}
		}
	}
}

// breaches feeds events through the real aggregation and returns the
// "account rule" pairs that the default rules find breached at any of the times.
func breaches(t *testing.T, events []telemetry.Event, times ...time.Time) []string {
	t.Helper()
	ruleSet, err := rules.Default()
	if err != nil {
		t.Fatal(err)
	}
	accounts := map[string]*metrics.Account{}
	minutes := map[string]map[string]*metrics.Minute{}
	for _, e := range events {
		at, err := e.Time()
		if err != nil {
			t.Fatal(err)
		}
		a := accounts[e.AccountID]
		if a == nil {
			a = &metrics.Account{AccountID: e.AccountID}
			accounts[e.AccountID], minutes[e.AccountID] = a, map[string]*metrics.Minute{}
		}
		a.EventsTotal++
		if at.After(a.LastSeenAt) {
			a.LastSeenAt = at
		}
		key := metrics.MinuteKey(at)
		m := minutes[e.AccountID][key]
		if m == nil {
			m = &metrics.Minute{AccountID: e.AccountID, Minute: key, Latency: make([]int, len(metrics.LatencyBoundsMS))}
			minutes[e.AccountID][key] = m
		}
		m.Total++
		if e.Status == telemetry.StatusError {
			m.Errors++
		}
		if e.LatencyMS != nil {
			m.Latency[metrics.BucketIndex(*e.LatencyMS)]++
		}
	}
	found := map[string]bool{}
	for _, now := range times {
		for id, a := range accounts {
			var ms []metrics.Minute
			for _, m := range minutes[id] {
				ms = append(ms, *m)
			}
			for _, r := range rules.Evaluate(ruleSet, *a, ms, now) {
				if r.State == rules.Breached {
					found[id+" "+r.Rule.ID] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func TestNormalNeverBreaches(t *testing.T) {
	// Every minute of the run, as an evaluator following it live would see it.
	var times []time.Time
	for i := range 13 {
		times = append(times, end.Add(time.Duration(i-10)*time.Minute))
	}
	for _, perMinute := range []int{1, 4, 5, 20, 24, 25, 26, 137, 1000} {
		seeds := 50
		if perMinute > 100 {
			seeds = 3
		}
		for seed := range seeds {
			events := traffic(config(Normal, fmt.Sprintf("seed-%d", seed), perMinute), 10)
			if got := breaches(t, events, times...); len(got) > 0 {
				t.Fatalf("per minute %d, seed %d: %v", perMinute, seed, got)
			}
		}
	}
}

func TestAnomaliesBreachTheIntendedRules(t *testing.T) {
	for _, perMinute := range []int{5, 10, 60} {
		for seed := range 20 {
			run := fmt.Sprintf("seed-%d", seed)
			later := []time.Time{end, end.Add(time.Minute)}

			spike := config(Spike, run, perMinute)
			spike.AnomalyFrom = end.Add(-5 * time.Minute)
			want := []string{"acct-test-001 error-rate", "acct-test-001 latency-p95"}
			if got := breaches(t, traffic(spike, 10), later...); !slices.Equal(got, want) {
				t.Fatalf("spike, per minute %d, seed %d: %v", perMinute, seed, got)
			}
			if got := breaches(t, traffic(spike, 10)[:5*3*perMinute], spike.AnomalyFrom); len(got) > 0 {
				t.Fatalf("spike breached before it started: %v", got)
			}

			silent := config(Silent, run, perMinute)
			silent.AnomalyFrom = end.Add(-15 * time.Minute)
			want = []string{"acct-test-001 inactivity"}
			if got := breaches(t, traffic(silent, 20), later...); !slices.Equal(got, want) {
				t.Fatalf("silent, per minute %d, seed %d: %v", perMinute, seed, got)
			}
		}
	}
}
