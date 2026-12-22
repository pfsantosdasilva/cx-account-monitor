package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const testToken = "test-ingest-token-value"

var start = time.Date(2026, 1, 2, 3, 4, 30, 0, time.UTC)

// fake is a clock that only moves when told to, and an API that records events.
type fake struct {
	mu     sync.Mutex
	at     time.Time
	events []telemetry.Event
	ids    map[string]bool
	// onRequest may move the clock or cancel; it returns the status.
	onRequest func() int
}

func newFake(t *testing.T) (*fake, string) {
	t.Helper()
	f := &fake{at: start, ids: map[string]bool{}, onRequest: func() int { return http.StatusAccepted }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch telemetry.Batch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			return // cut short by an abort; the counts of the tests cover the rest
		}
		status := f.onRequest()
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := batch.Validate(f.at); err != nil {
			t.Errorf("invalid batch: %v", err)
		}
		for _, e := range batch.Events {
			f.events = append(f.events, e)
			f.ids[e.EventID] = true
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// count is safe while requests cut short by the client are still being served.
func (f *fake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fake) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at = f.at.Add(d)
}

func (f *fake) clock() clock {
	return clock{
		now: func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.at
		},
		sleep: func(_ context.Context, d time.Duration) { f.advance(d) },
	}
}

func (f *fake) run(ctx context.Context, url string, args ...string) (string, error) {
	var out strings.Builder
	err := run(ctx, append([]string{"-url", url}, args...), func(string) string { return testToken }, &out, f.clock())
	return out.String(), err
}

func TestRun(t *testing.T) {
	tests := []struct {
		args    string
		events  int
		summary string
	}{
		{"", 500, "affected=none sent=500 accepted=500 failed=0"},
		{"-scenario spike", 500, "affected=acct-sim-001 sent=500 accepted=500"},
		{"-scenario silent", 850, "affected=acct-sim-001 sent=850 accepted=850"},
		{"-scenario load -rate 50 -duration 10s", 500, "sent=500 accepted=500 failed=0 elapsed=10s rate=50.0/s p50="},
		{"-live -duration 2m -accounts 2 -per-minute 6", 0, "failed=0"},
		{"-live -max-events 30", 30, "(stopped at -max-events)"},
		{"-accounts 1 -prefix test- -minutes 5", 50, "accounts=test-001..test-001"},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			f, url := newFake(t)
			out, err := f.run(context.Background(), url, strings.Fields(tt.args)...)
			if err != nil {
				t.Fatal(err)
			}
			// A live run starts mid-minute, so its count varies with the run id.
			if tt.events > 0 && len(f.events) != tt.events || len(f.ids) != len(f.events) || len(f.events) == 0 {
				t.Errorf("sent %d events, %d ids, want %d", len(f.events), len(f.ids), tt.events)
			}
			if tt.events == 0 && (len(f.events) < 20 || len(f.events) > 24) {
				t.Errorf("sent %d events in 2 live minutes", len(f.events))
			}
			if !strings.Contains(out, tt.summary) || strings.Contains(out, testToken) {
				t.Errorf("summary = %q, want %q", out, tt.summary)
			}
		})
	}
}

func TestBackfillEndsAtTheLastCompleteMinute(t *testing.T) {
	f, url := newFake(t)
	if _, err := f.run(context.Background(), url, "-scenario", "silent"); err != nil {
		t.Fatal(err)
	}
	last := map[string]time.Time{}
	for _, e := range f.events {
		if at, _ := e.Time(); at.After(last[e.AccountID]) {
			last[e.AccountID] = at
		}
	}
	end := start.Truncate(time.Minute)
	for id, at := range last {
		quiet := id == "acct-sim-001"
		if quiet && !at.Before(end.Add(-silentFor)) || !quiet && (at.Before(end.Add(-time.Minute)) || !at.Before(end)) {
			t.Errorf("%s last seen at %s", id, at)
		}
	}
}

func TestRunRejects(t *testing.T) {
	tests := []struct{ args, want string }{
		{"-scenario nope", "-scenario"},
		{"more", "unexpected argument"},
		{"-scenario spike -live", "-live"},
		{"-scenario load -live", "-live"},
		{"-scenario load -minutes 5", "-minutes"},
		{"-duration 1m", "-duration"},
		{"-rate 5", "-rate"},
		{"-scenario load -per-minute 5", "-per-minute"},
		{"-scenario load -duration 2h", "-duration"},
		{"-scenario load -rate 0", "-rate"},
		{"-accounts 0", "-accounts"},
		{"-per-minute 0", "-per-minute"},
		{"-max-events 0", "-max-events"},
		{"-minutes 4", "-minutes"},
		{"-scenario spike -minutes 5", "-minutes"},
		{"-scenario spike -per-minute 4", "-per-minute"},
		{"-scenario silent -minutes 16", "-minutes"},
		{"-scenario silent -per-minute 1 -minutes 34", "-minutes"},
		{"-prefix a/b", "-prefix"},
		{"-max-events 499", "would send 500 events"},
		{"-scenario load -rate 1000 -duration 11s", "would send 11000 events"},
		{"-live -duration 1h -accounts 20", "would send 12000 events"},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			f, url := newFake(t)
			_, err := f.run(context.Background(), url, strings.Fields(tt.args)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if len(f.events) > 0 {
				t.Error("events were sent")
			}
		})
	}
	err := run(context.Background(), nil, func(string) string { return "" }, io.Discard, realClock())
	if err == nil || !strings.Contains(err.Error(), "INGEST_TOKEN") {
		t.Errorf("without a token: %v", err)
	}
}

func TestLoadDropsWhatTheAPICannotTake(t *testing.T) {
	f, url := newFake(t)
	f.onRequest = func() int { f.advance(time.Second); return http.StatusAccepted }
	out, err := f.run(context.Background(), url, "-scenario", "load", "-rate", "1000", "-duration", "3s", "-max-events", "3000")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.events) == 0 || len(f.events) >= 3000 {
		t.Fatalf("sent %d of 3000 events: %s", len(f.events), out)
	}
}

func TestRejectedRequestEndsTheRun(t *testing.T) {
	f, url := newFake(t)
	f.onRequest = func() int { return http.StatusUnauthorized }
	out, err := f.run(context.Background(), url, "-minutes", "100", "-max-events", "5000")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out, "failed=0") || f.count() > 2*concurrency*telemetry.MaxBatchSize {
		t.Fatalf("%d events sent: %s", f.count(), out)
	}
}

func TestInterrupt(t *testing.T) {
	f, url := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onRequest = func() int { cancel(); return http.StatusAccepted }
	out, err := f.run(ctx, url, "-live")
	if err != nil || !strings.Contains(out, "failed=0") || !strings.Contains(out, "(interrupted)") {
		t.Fatalf("err %v, summary %q", err, out)
	}
}
