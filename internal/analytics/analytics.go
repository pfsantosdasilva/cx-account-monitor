// Package analytics ranks accounts over a range of days. Anyone can ask for it,
// so results are cached and the queries of a day are capped.
package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

const (
	maxAccounts = 10
	// maxDays is the longest range, and how far back it may start: the daily
	// rollups live 9 days.
	maxDays      = 8
	cacheTTL     = time.Minute
	queryTimeout = 5 * time.Second
	day          = 24 * time.Hour
)

// ErrLimitReached means that the day's budget of queries is used up.
var ErrLimitReached = errors.New("daily analytics limit reached")

// Ranker ranks the accounts by errors over the UTC days of from to to.
type Ranker interface {
	TopErrors(ctx context.Context, from, to time.Time, limit int) ([]metrics.AccountErrors, error)
}

// Budget takes n queries from the budget of the day of at; false means it is full.
type Budget interface {
	Reserve(ctx context.Context, at time.Time, n, limit int) (bool, error)
}

// Range is a validated range of UTC days, both included.
type Range struct{ From, To time.Time }

// ParseRange reads from and to out of a raw query. The error is safe to send to
// the client: it never repeats the input.
func ParseRange(raw string, now time.Time) (Range, error) {
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) != 2 || len(query["from"]) != 1 || len(query["to"]) != 1 {
		return Range{}, errors.New("the parameters are from and to, each given once")
	}
	from, fromErr := time.Parse(time.DateOnly, query["from"][0])
	to, toErr := time.Parse(time.DateOnly, query["to"][0])
	today := now.UTC().Truncate(day)
	switch {
	case fromErr != nil || toErr != nil:
		return Range{}, errors.New("from and to must be dates as YYYY-MM-DD")
	case from.After(to):
		return Range{}, errors.New("from must not be after to")
	case to.After(today):
		return Range{}, errors.New("to must not be after today (UTC)")
	case from.Before(today.Add(-maxDays * day)):
		return Range{}, fmt.Errorf("from must not be more than %d days ago", maxDays)
	case to.Sub(from) >= maxDays*day:
		return Range{}, fmt.Errorf("the range must be at most %d days", maxDays)
	}
	return Range{From: from, To: to}, nil
}

// Result is shared by every caller: it must not be modified.
type Result struct {
	GeneratedAt time.Time
	Accounts    []metrics.AccountErrors // never nil
}

// call is one query, running or finished; done is closed when it finishes.
type call struct {
	done   chan struct{}
	result *Result
	err    error
}

// Service answers rankings from an in-process cache.
type Service struct {
	ranker Ranker
	budget Budget
	limit  int
	logger *slog.Logger
	now    func() time.Time

	mu      sync.Mutex // guards the maps, never held during a query
	cache   map[Range]*Result
	running map[Range]*call
}

// New returns a service that runs at most dailyCap queries on a UTC day.
func New(r Ranker, b Budget, dailyCap int, logger *slog.Logger) *Service {
	return &Service{
		ranker: r, budget: b, limit: dailyCap, logger: logger, now: time.Now,
		cache: map[Range]*Result{}, running: map[Range]*call{},
	}
}

// TopErrors returns the ranking of a range, at most 60s old. Callers that arrive
// during a query for the same range share its outcome. Errors are not cached.
func (s *Service) TopErrors(ctx context.Context, r Range) (*Result, error) {
	s.mu.Lock()
	now := s.now()
	for key, result := range s.cache {
		if now.Sub(result.GeneratedAt) >= cacheTTL {
			delete(s.cache, key)
		}
	}
	if result := s.cache[r]; result != nil {
		s.mu.Unlock()
		return result, nil
	}
	if c := s.running[r]; c != nil {
		s.mu.Unlock()
		select {
		case <-c.done:
			return c.result, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	s.running[r] = c
	s.mu.Unlock()

	c.result, c.err = s.query(ctx, r, now)

	s.mu.Lock()
	defer s.mu.Unlock()
	if c.err == nil {
		s.cache[r] = c.result
	}
	delete(s.running, r)
	close(c.done)
	return c.result, c.err
}

func (s *Service) query(parent context.Context, r Range, now time.Time) (*Result, error) {
	// A client that hangs up must not fail the query that others wait for.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), queryTimeout)
	defer cancel()

	// Reserved first: without a successful write there is no query.
	ok, err := s.budget.Reserve(ctx, now, 1, s.limit)
	if err != nil {
		s.logger.ErrorContext(ctx, "analytics budget failed", "error", err.Error())
		return nil, err
	}
	if !ok {
		return nil, ErrLimitReached
	}
	ranked, err := s.ranker.TopErrors(ctx, r.From, r.To, maxAccounts)
	if err != nil {
		s.logger.ErrorContext(ctx, "analytics query failed", "error", err.Error())
		return nil, err
	}
	return &Result{
		GeneratedAt: now.UTC().Truncate(time.Second),
		Accounts:    append([]metrics.AccountErrors{}, ranked...),
	}, nil
}
