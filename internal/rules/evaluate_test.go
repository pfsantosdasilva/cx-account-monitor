package rules

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

var now = time.Date(2026, 1, 10, 12, 0, 30, 0, time.UTC)

// minute is a bucket ago minutes before the current one, with every latency in
// the bucket of latencyMS.
func minute(ago, total, failed, latencyMS int) metrics.Minute {
	m := metrics.Minute{
		Minute:  metrics.MinuteKey(now.Add(-time.Duration(ago) * time.Minute)),
		Total:   total,
		Errors:  failed,
		Latency: make([]int, len(metrics.LatencyBoundsMS)),
	}
	m.Latency[metrics.BucketIndex(latencyMS)] = total
	return m
}

func defaultRule(t *testing.T, typ Type) Rule {
	t.Helper()
	all, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	return all[slices.IndexFunc(all, func(r Rule) bool { return r.Type == typ })]
}

func TestEvaluateWindow(t *testing.T) {
	ms := func(ago, total, latency int) metrics.Minute { return minute(ago, total, 0, latency) }
	tests := []struct {
		name    string
		typ     Type
		minutes []metrics.Minute
		state   State
		value   float64
	}{
		{"25% over 5 minutes", ErrorRate, []metrics.Minute{minute(1, 20, 5, 50), minute(5, 20, 5, 50)}, Breached, 0.25},
		{"exactly 10%", ErrorRate, []metrics.Minute{minute(1, 20, 2, 50)}, Healthy, 0.10},
		{"just above 10%", ErrorRate, []metrics.Minute{minute(1, 1000, 101, 50)}, Breached, 0.101},
		{"below min events", ErrorRate, []metrics.Minute{minute(1, 19, 19, 50)}, Insufficient, 1},
		{"at min events", ErrorRate, []metrics.Minute{minute(1, 20, 0, 50)}, Healthy, 0},
		{"no minutes", ErrorRate, nil, Insufficient, 0},
		{"current minute ignored", ErrorRate, []metrics.Minute{minute(0, 100, 100, 50)}, Insufficient, 0},
		{"window start included", ErrorRate, []metrics.Minute{minute(5, 20, 20, 50)}, Breached, 1},
		{"before window excluded", ErrorRate, []metrics.Minute{minute(6, 20, 20, 50)}, Insufficient, 0},
		{"p95 exactly at threshold", LatencyP95, []metrics.Minute{ms(1, 20, 2000)}, Healthy, 2000},
		{"p95 next bucket", LatencyP95, []metrics.Minute{ms(1, 20, 2001)}, Breached, 5000},
		{"p95 below min samples", LatencyP95, []metrics.Minute{ms(1, 19, 8000)}, Insufficient, 10000},
		{"p95 events without latency", LatencyP95, []metrics.Minute{{Minute: minute(1, 0, 0, 1).Minute, Total: 100}}, Insufficient, 0},
		{"p95 no minutes", LatencyP95, nil, Insufficient, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate([]Rule{defaultRule(t, tt.typ)}, metrics.Account{AccountID: "acct-1"}, tt.minutes, now)[0]
			if got.State != tt.state || got.Value != tt.value {
				t.Errorf("got %s %v, want %s %v (%s)", got.State, got.Value, tt.state, tt.value, got.Summary)
			}
		})
	}
}

func TestEvaluateJustAboveLatencyThreshold(t *testing.T) {
	r := defaultRule(t, LatencyP95)
	r.Threshold = 1999
	got := Evaluate([]Rule{r}, metrics.Account{}, []metrics.Minute{minute(1, 20, 0, 2000)}, now)[0]
	if got.State != Breached {
		t.Errorf("state = %s", got.State)
	}
}

func TestEvaluateInactivity(t *testing.T) {
	seen := func(ago time.Duration, total int) metrics.Account {
		return metrics.Account{AccountID: "acct-1", EventsTotal: total, LastSeenAt: now.Add(-ago)}
	}
	tests := []struct {
		name    string
		account metrics.Account
		state   State
		value   float64
	}{
		{"exactly at threshold", seen(15*time.Minute, 20), Breached, 15},
		{"just below", seen(15*time.Minute-time.Second, 20), Healthy, 15 - 1.0/60},
		{"just above", seen(15*time.Minute+30*time.Second, 20), Breached, 15.5},
		{"below lifetime minimum", seen(time.Hour, 19), Insufficient, 60},
		{"future last seen", seen(-time.Hour, 20), Healthy, 0},
		{"never seen", metrics.Account{AccountID: "acct-1", EventsTotal: 50}, Insufficient, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate([]Rule{defaultRule(t, Inactivity)}, tt.account, nil, now)[0]
			if got.State != tt.state || got.Value-tt.value > 1e-9 || tt.value-got.Value > 1e-9 {
				t.Errorf("got %s %v, want %s %v (%s)", got.State, got.Value, tt.state, tt.value, got.Summary)
			}
		})
	}
}

func TestEvaluateOrderZoneAndInputs(t *testing.T) {
	all, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	account := metrics.Account{AccountID: "acct-1", EventsTotal: 60, LastSeenAt: now}
	minutes := []metrics.Minute{minute(3, 20, 9, 5000), minute(1, 20, 0, 50), minute(5, 20, 6, 100)}
	rulesBefore, minutesBefore := slices.Clone(all), slices.Clone(minutes)

	got := Evaluate(all, account, minutes, now)
	if !slices.Equal(all, rulesBefore) || !reflect.DeepEqual(minutes, minutesBefore) {
		t.Error("inputs were modified")
	}
	for i, res := range got {
		if res.Rule != all[i] {
			t.Errorf("result %d is for %s", i, res.Rule.ID)
		}
	}
	slices.Reverse(minutes)
	if again := Evaluate(all, account, minutes, now); !slices.Equal(got, again) {
		t.Errorf("order changed the result: %+v != %+v", again, got)
	}
	zoned := now.In(time.FixedZone("test", 5*3600+45*60))
	if again := Evaluate(all, account, minutes, zoned); !slices.Equal(got, again) {
		t.Errorf("time zone changed the result: %+v != %+v", again, got)
	}
}

func TestEvaluateSummaries(t *testing.T) {
	all, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	account := metrics.Account{AccountID: "acct-1", EventsTotal: 40, LastSeenAt: now.Add(-16 * time.Minute)}
	got := Evaluate(all, account, []metrics.Minute{minute(1, 40, 10, 5000)}, now)
	want := []string{
		"account acct-1: error rate 25.0% over the last 5 minutes (threshold 10%)",
		"account acct-1: p95 latency 5000 ms over the last 5 minutes (threshold 2000 ms)",
		"account acct-1: silent for 16 minutes (threshold 15 minutes)",
	}
	for i, res := range got {
		if res.Summary != want[i] {
			t.Errorf("summary = %q, want %q", res.Summary, want[i])
		}
	}

	account.AccountID = strings.Repeat("é", 2000)
	for _, res := range Evaluate(all, account, nil, now) {
		if n := utf8.RuneCountInString(res.Summary); n != maxSummaryLen || !utf8.ValidString(res.Summary) {
			t.Errorf("summary has %d characters", n)
		}
	}
}

func TestEvaluateUnknownTypeIsNotHealthy(t *testing.T) {
	got := Evaluate([]Rule{{Type: "cpu"}}, metrics.Account{}, nil, now)
	if got[0].State != Insufficient {
		t.Errorf("state = %s", got[0].State)
	}
}
