//go:build integration

package dynamo_test

import (
	"slices"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

func TestWindowAndP95(t *testing.T) {
	ctx, store := newStore(t)
	from := recent()
	to := from.Add(2 * time.Minute)
	// Recorded newest first: the last one is outside [from, to).
	record(ctx, t, store, event("tel-test-after", telemetry.StatusError, to, 9000), false)
	record(ctx, t, store, event("tel-test-second", telemetry.StatusError, from.Add(time.Minute), 2300), false)
	for _, id := range []string{"tel-test-a", "tel-test-b", "tel-test-c"} {
		record(ctx, t, store, event(id, telemetry.StatusOK, from, 120), false)
	}

	w, err := store.Window(ctx, "acct-test", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if w.Total != 4 || w.Errors != 1 || w.ErrorRate != 0.25 || w.LatencyCount != 4 {
		t.Fatalf("window = %+v", w)
	}
	if ms, ok := metrics.P95(w.Latency); !ok || ms != 5000 {
		t.Fatalf("p95 = %d, %v, want 5000", ms, ok)
	}

	summary, err := store.Summary(ctx, "acct-test")
	if err != nil {
		t.Fatal(err)
	}
	if summary.EventsTotal != 5 || !summary.LastSeenAt.Equal(to) {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestListAccounts(t *testing.T) {
	ctx, store := newStore(t)
	for i, account := range []string{"acct-test-b", "acct-test-a", "acct-test-a"} {
		e := event("tel-test-list-"+string(rune('a'+i)), telemetry.StatusOK, recent(), 10)
		e.AccountID = account
		record(ctx, t, store, e, false)
	}
	want := []string{"acct-test-a", "acct-test-b"}
	// The index is eventually consistent.
	var got []string
	var err error
	for range 20 {
		if got, err = store.ListAccounts(ctx); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(got, want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("accounts = %v, want %v", got, want)
}

func TestTopErrors(t *testing.T) {
	ctx, store := newStore(t)
	// Noon today and yesterday, so that each event's day is known. Noon today
	// may be ahead of now, which the store does not mind.
	today := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	yesterday := today.AddDate(0, 0, -1)
	add := func(id, account, status string, at time.Time, duplicate bool) {
		e := event(id, status, at, 10)
		e.AccountID = account
		record(ctx, t, store, e, duplicate)
	}
	// acct-test-a: 1 error a day; acct-test-b: 3 today; acct-test-c: none.
	add("tel-test-a1", "acct-test-a", telemetry.StatusError, yesterday, false)
	add("tel-test-a2", "acct-test-a", telemetry.StatusError, today, false)
	for _, id := range []string{"tel-test-b1", "tel-test-b2", "tel-test-b3"} {
		add(id, "acct-test-b", telemetry.StatusError, today, false)
	}
	add("tel-test-b3", "acct-test-b", telemetry.StatusError, today, true)
	add("tel-test-c1", "acct-test-c", telemetry.StatusOK, yesterday, false)

	entry := func(account string, errs, total int) metrics.AccountErrors {
		return metrics.AccountErrors{AccountID: account, Errors: errs, Total: total}
	}
	tests := []struct {
		name  string
		from  time.Time
		limit int
		want  []metrics.AccountErrors
	}{
		{"two days", yesterday, 10, []metrics.AccountErrors{entry("acct-test-b", 3, 3), entry("acct-test-a", 2, 2), entry("acct-test-c", 0, 1)}},
		{"today only", today, 10, []metrics.AccountErrors{entry("acct-test-b", 3, 3), entry("acct-test-a", 1, 1)}},
		{"limit", yesterday, 1, []metrics.AccountErrors{entry("acct-test-b", 3, 3)}},
	}
	for _, tt := range tests {
		var got []metrics.AccountErrors
		var err error
		// The account index is eventually consistent.
		for range 20 {
			if got, err = store.TopErrors(ctx, tt.from, today, tt.limit); err != nil {
				t.Fatal(err)
			}
			if slices.Equal(got, tt.want) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
