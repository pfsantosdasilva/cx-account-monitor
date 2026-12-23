package analytics

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

var testNow = time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)

func TestParseRange(t *testing.T) {
	tests := []struct {
		name, query string
		ok          bool
	}{
		{"today", "from=2026-01-20&to=2026-01-20", true},
		{"eight days", "from=2026-01-13&to=2026-01-20", true},
		{"oldest start", "from=2026-01-12&to=2026-01-19", true},
		{"nine days", "from=2026-01-12&to=2026-01-20", false},
		{"too old", "from=2026-01-11&to=2026-01-12", false},
		{"future", "from=2026-01-20&to=2026-01-21", false},
		{"reversed", "from=2026-01-20&to=2026-01-19", false},
		{"missing", "from=2026-01-20", false},
		{"duplicate", "from=2026-01-20&from=2026-01-20&to=2026-01-20", false},
		{"unknown", "from=2026-01-20&to=2026-01-20&x=1", false},
		{"malformed date", "from=2026-1-20&to=2026-01-20", false},
		{"malformed query", "from=%zz&to=2026-01-20", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseRange(tt.query, testNow); (err == nil) != tt.ok {
				t.Fatalf("err %v", err)
			}
		})
	}
}

type fake struct {
	reserves, queries atomic.Int32
	full              bool
	budgetErr         error
	rankErr           error
	gate              chan struct{} // when set, queries wait for it
}

func (f *fake) Reserve(context.Context, time.Time, int, int) (bool, error) {
	f.reserves.Add(1)
	return !f.full, f.budgetErr
}

func (f *fake) TopErrors(ctx context.Context, _, _ time.Time, _ int) ([]metrics.AccountErrors, error) {
	f.queries.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	return nil, errors.Join(f.rankErr, ctx.Err())
}

func newService(f *fake) *Service {
	s := New(f, f, 10, slog.New(slog.DiscardHandler))
	s.now = func() time.Time { return testNow }
	return s
}

func TestCache(t *testing.T) {
	f := &fake{}
	s := newService(f)
	now := testNow
	s.now = func() time.Time { return now }
	for _, step := range []struct {
		after time.Duration
		want  int32
	}{{0, 1}, {59 * time.Second, 1}, {time.Second, 2}} {
		now = now.Add(step.after)
		result, err := s.TopErrors(context.Background(), Range{})
		if err != nil || result.Accounts == nil || f.queries.Load() != step.want || f.reserves.Load() != step.want {
			t.Fatalf("err %v, %d queries, %d reserves", err, f.queries.Load(), f.reserves.Load())
		}
	}
}

func TestFailures(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		fake    *fake
		want    error
		queries int32
	}{
		{"budget full", &fake{full: true}, ErrLimitReached, 0},
		{"budget error", &fake{budgetErr: boom}, boom, 0},
		{"ranker error", &fake{rankErr: boom}, boom, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newService(tt.fake)
			for range 2 { // not cached: asked again
				if _, err := s.TopErrors(context.Background(), Range{}); !errors.Is(err, tt.want) {
					t.Fatalf("err %v", err)
				}
			}
			if tt.fake.queries.Load() != tt.queries || tt.fake.reserves.Load() != 2 {
				t.Fatalf("%d queries, %d reserves", tt.fake.queries.Load(), tt.fake.reserves.Load())
			}
		})
	}
}

func TestConcurrentAndCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{gate: make(chan struct{})}
		s := newService(f)
		leaving, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		ask := func(ctx context.Context, want error) {
			wg.Go(func() {
				if _, err := s.TopErrors(ctx, Range{}); !errors.Is(err, want) {
					t.Errorf("err %v, want %v", err, want)
				}
			})
		}
		// The first caller runs the query; its hanging up must not fail it.
		leader, cancelLeader := context.WithCancel(context.Background())
		ask(leader, nil)
		synctest.Wait()
		ask(leaving, context.Canceled)
		for range 5 {
			ask(context.Background(), nil)
		}
		synctest.Wait()
		cancel()
		cancelLeader()
		synctest.Wait()
		close(f.gate)
		wg.Wait()
		if f.queries.Load() != 1 || f.reserves.Load() != 1 {
			t.Errorf("%d queries, %d reserves", f.queries.Load(), f.reserves.Load())
		}
	})
}
