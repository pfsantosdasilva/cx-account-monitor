package simulator

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

var demoDay = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func demoAt(hour, minute int) []telemetry.Event {
	return DemoSlot(demoDay.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute))
}

func TestLastSlot(t *testing.T) {
	for _, tt := range []struct{ now, want time.Duration }{
		{10 * time.Minute, 5 * time.Minute},
		{14*time.Minute + 59*time.Second, 5 * time.Minute},
		{0, -5 * time.Minute},
	} {
		if got := LastSlot(demoDay.Add(tt.now)); !got.Equal(demoDay.Add(tt.want)) {
			t.Errorf("LastSlot(+%s) = %s, want +%s", tt.now, got, tt.want)
		}
	}
}

func TestDemoSlotCounts(t *testing.T) {
	tests := []struct {
		name         string
		hour, minute int
		want         [4]int // events of each account
	}{
		{"baseline", 1, 0, [4]int{2, 2, 2, 2}},
		{"spike starts", 3, 0, [4]int{40, 2, 2, 2}},
		{"spike second slot", 21, 5, [4]int{40, 2, 2, 2}},
		{"spike over", 9, 10, [4]int{2, 2, 2, 2}},
		{"silence starts", 6, 0, [4]int{2, 0, 2, 2}},
		{"silence last slot", 18, 35, [4]int{2, 0, 2, 2}},
		{"silence over", 18, 40, [4]int{2, 2, 2, 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got [4]int
			events := demoAt(tt.hour, tt.minute)
			for _, e := range events {
				n, ok := strings.CutPrefix(e.AccountID, "acct-demo-sim-00")
				if !ok {
					t.Fatalf("account %s", e.AccountID)
				}
				got[n[0]-'1']++
			}
			if got != tt.want {
				t.Errorf("events per account = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(events, demoAt(tt.hour, tt.minute)) {
				t.Error("the same slot gave other events")
			}
		})
	}
}

func TestDemoDay(t *testing.T) {
	seen := map[string]bool{}
	total := 0
	for slot := demoDay; slot.Before(demoDay.Add(24 * time.Hour)); slot = slot.Add(SlotLength) {
		for _, e := range DemoSlot(slot) {
			total++
			if seen[e.EventID] {
				t.Fatalf("event id %s repeats", e.EventID)
			}
			seen[e.EventID] = true
			if err := e.Validate(slot.Add(SlotLength)); err != nil {
				t.Fatal(err)
			}
			at, err := e.Time()
			if err != nil || at.Before(slot) || !at.Before(slot.Add(SlotLength)) {
				t.Fatalf("event at %s outside the slot %s", e.OccurredAt, slot)
			}
		}
	}
	if total != 2576 {
		t.Errorf("a day has %d events, want 2576 (the default cap is 3000)", total)
	}
}

// The default rules, run every minute over a day of scheduled traffic, as
// published 30 s after each slot: only the planned anomalies breach.
func TestDemoDayAgainstDefaultRules(t *testing.T) {
	all, err := rules.Default()
	if err != nil {
		t.Fatal(err)
	}
	accounts := map[string]*metrics.Account{}
	minutes := map[string][]metrics.Minute{}
	add := func(e telemetry.Event) {
		at, err := e.Time()
		if err != nil {
			t.Fatal(err)
		}
		a := accounts[e.AccountID]
		if a == nil {
			a = &metrics.Account{AccountID: e.AccountID}
			accounts[e.AccountID] = a
		}
		a.EventsTotal++
		if at.After(a.LastSeenAt) {
			a.LastSeenAt = at
		}
		list := minutes[e.AccountID]
		key := metrics.MinuteKey(at)
		if len(list) == 0 || list[len(list)-1].Minute != key {
			list = append(list, metrics.Minute{Minute: key, Latency: make([]int, len(metrics.LatencyBoundsMS))})
		}
		m := &list[len(list)-1]
		m.Total++
		if e.Status == telemetry.StatusError {
			m.Errors++
		}
		m.Latency[metrics.BucketIndex(*e.LatencyMS)]++
		minutes[e.AccountID] = list[max(0, len(list)-10):]
	}

	breached := map[string]map[int]bool{} // "account rule" -> hours
	next := demoDay.Add(-time.Hour)       // an hour of warm-up
	for now := next.Add(SlotLength + 30*time.Second); now.Before(demoDay.Add(24 * time.Hour)); now = now.Add(time.Minute) {
		for ; !next.Add(SlotLength).After(now); next = next.Add(SlotLength) {
			for _, e := range DemoSlot(next) {
				add(e)
			}
		}
		if now.Before(demoDay) {
			continue
		}
		for id, a := range accounts {
			for _, r := range rules.Evaluate(all, *a, minutes[id], now) {
				if r.State != rules.Breached {
					continue
				}
				name := id + " " + r.Rule.ID
				if breached[name] == nil {
					breached[name] = map[int]bool{}
				}
				breached[name][now.Hour()] = true
			}
		}
	}
	spikes := map[int]bool{3: true, 9: true, 15: true, 21: true}
	want := map[string]map[int]bool{
		"acct-demo-sim-001 error-rate":  spikes,
		"acct-demo-sim-001 latency-p95": spikes,
		"acct-demo-sim-002 inactivity":  {6: true, 18: true},
	}
	if !reflect.DeepEqual(breached, want) {
		t.Errorf("breached = %v, want %v", breached, want)
	}
}
