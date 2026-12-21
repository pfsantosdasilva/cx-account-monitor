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
