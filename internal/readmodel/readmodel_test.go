package readmodel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

var start = time.Date(2026, 1, 2, 12, 0, 30, 0, time.UTC)

type fakeStore struct {
	ids       []string
	summaries map[string]metrics.Account
	minutes   map[string][]metrics.Minute
	incidents map[string][]incidents.Incident
	gate      chan struct{} // when set, ListAccounts waits for it

	mu     sync.Mutex
	err    error // returned by Incidents
	builds int
}

func (f *fakeStore) ListAccounts(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	f.builds++
	f.mu.Unlock()
	if f.gate != nil {
		<-f.gate
	}
	return f.ids, ctx.Err()
}

func (f *fakeStore) Summary(_ context.Context, id string) (metrics.Account, error) {
	return f.summaries[id], nil
}

func (f *fakeStore) Minutes(_ context.Context, id string, _, _ time.Time) ([]metrics.Minute, error) {
	return f.minutes[id], nil
}

func (f *fakeStore) Incidents(_ context.Context, id string) ([]incidents.Incident, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.incidents[id], f.err
}

func (f *fakeStore) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func newReader(f *fakeStore, now *time.Time) *Reader {
	r := New(f, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.now = func() time.Time { return *now }
	return r
}

func TestSnapshot(t *testing.T) {
	now := start
	incident := func(id, account, rule string, status incidents.Status, opened time.Duration) incidents.Incident {
		i := incidents.Incident{
			ID: id, AccountID: account, RuleID: rule, Status: status,
			OpenedAt: now.Add(opened), ExpiresAt: now.Add(time.Hour),
		}
		if status == incidents.Resolved {
			i.ResolvedAt = now
		}
		return i
	}
	expired := incident("expired", "b", "inactivity", incidents.Open, -time.Hour)
	expired.ExpiresAt = now

	latency := make([]int, len(metrics.LatencyBoundsMS))
	latency[2] = 4
	f := &fakeStore{
		ids:       []string{"a", "b"},
		summaries: map[string]metrics.Account{"a": {EventsTotal: 9, LastSeenAt: start.Add(-90 * time.Second)}},
		minutes: map[string][]metrics.Minute{"a": {
			{Minute: "2026-01-02T11:59", Total: 4, Errors: 1, Latency: latency},
			{Minute: "2026-01-02T12:00", Total: 100}, // the current minute
		}},
		incidents: map[string][]incidents.Incident{
			"a": {
				incident("old-resolved", "a", "latency-p95", incidents.Resolved, -time.Minute),
				incident("older-open", "a", "error-rate", incidents.Open, -2*time.Hour),
			},
			"b": {
				expired,
				incident("tie", "b", "error-rate", incidents.Open, -2*time.Hour),
				incident("newest-open", "b", "latency-p95", incidents.Open, -time.Minute),
			},
		},
	}
	s, err := newReader(f, &now).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var order []string
	for _, i := range s.Incidents {
		order = append(order, i.ID)
		if (i.ResolvedAt == nil) != (i.Status == "open") {
			t.Errorf("%s: resolved_at = %v", i.ID, i.ResolvedAt)
		}
	}
	if want := []string{"newest-open", "older-open", "tie", "old-resolved"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
	a, b := s.Accounts[0], s.Accounts[1]
	if a.Status != StatusAlerting || a.OpenIncidents != 1 || a.EventsTotal != 9 || *a.InactiveSeconds != 90 {
		t.Errorf("a = %+v", a)
	}
	if w := a.Window; w.Minutes != 5 || w.Total != 4 || w.Errors != 1 || w.ErrorRate != 0.25 || w.P95MS == nil || *w.P95MS != 100 {
		t.Errorf("window of a = %+v", w)
	}
	if b.OpenIncidents != 2 || b.Window.P95MS != nil || b.LastSeenAt != nil || b.InactiveSeconds != nil {
		t.Errorf("b = %+v", b)
	}
	if s.Truncated {
		t.Error("truncated")
	}

	f.incidents, now = nil, now.Add(cacheTTL)
	if s, err = newReader(f, &now).Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.Accounts[0].Status != StatusOK || s.Incidents == nil {
		t.Errorf("without incidents: %+v", s)
	}
}

func TestSnapshotTruncates(t *testing.T) {
	now := start
	f := &fakeStore{}
	for i := range MaxAccounts + 1 {
		f.ids = append(f.ids, fmt.Sprintf("acct-%03d", i))
	}
	s, err := newReader(f, &now).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !s.Truncated || len(s.Accounts) != MaxAccounts || s.Accounts[MaxAccounts-1].AccountID != "acct-049" {
		t.Errorf("truncated = %v, %d accounts", s.Truncated, len(s.Accounts))
	}
}

func TestConcurrentCallersShareOneBuild(t *testing.T) {
	now := start
	f := &fakeStore{ids: []string{"a"}, gate: make(chan struct{})}
	r := newReader(f, &now)
	// The first caller has already hung up: its build must still succeed.
	gone, cancel := context.WithCancel(context.Background())
	cancel()

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := r.Snapshot(gone); err != nil {
				t.Error(err)
			}
		})
	}
	close(f.gate)
	wg.Wait()
	if f.builds != 1 {
		t.Errorf("builds = %d, want 1", f.builds)
	}
}

func TestCacheAndFailures(t *testing.T) {
	now := start
	broken := errors.New("test store failure")
	f := &fakeStore{ids: []string{"a"}, err: broken}
	r := newReader(f, &now)

	steps := []struct {
		name   string
		after  time.Duration // since the start
		err    error         // of the store
		builds int           // in total
		age    time.Duration // of the served snapshot; negative: an error
	}{
		{"no snapshot yet", 0, broken, 1, -1},
		{"backing off", time.Second, nil, 1, -1},
		{"after the back-off", 2 * time.Second, nil, 2, 0},
		{"within the TTL", 11 * time.Second, broken, 2, 9 * time.Second},
		{"stale after a failure", 12 * time.Second, broken, 3, 10 * time.Second},
		{"stale while backing off", 13 * time.Second, nil, 3, 11 * time.Second},
		{"too old", 62 * time.Second, broken, 4, -1},
		{"recovered", 64 * time.Second, nil, 5, 0},
	}
	for _, step := range steps {
		now = start.Add(step.after)
		f.fail(step.err)
		s, err := r.Snapshot(context.Background())
		switch {
		case step.age < 0:
			if !errors.Is(err, broken) {
				t.Errorf("%s: error = %v", step.name, err)
			}
		case err != nil:
			t.Errorf("%s: %v", step.name, err)
		case now.Sub(s.GeneratedAt) != step.age:
			t.Errorf("%s: age = %v, want %v", step.name, now.Sub(s.GeneratedAt), step.age)
		}
		if f.builds != step.builds {
			t.Errorf("%s: builds = %d, want %d", step.name, f.builds, step.builds)
		}
	}
}
