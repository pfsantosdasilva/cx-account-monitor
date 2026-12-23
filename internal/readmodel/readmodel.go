// Package readmodel builds the snapshot behind the public read API: the accounts
// and their incidents, all judged at the same instant. Anyone can ask for it, so
// it is cached and its cost per build is bounded.
package readmodel

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

const (
	// MaxAccounts bounds the reads of one build, and so its cost.
	MaxAccounts = 50

	cacheTTL = 10 * time.Second
	// maxStale is how old a snapshot may be and still be served when a rebuild fails.
	maxStale     = time.Minute
	failBackoff  = 2 * time.Second
	buildTimeout = 5 * time.Second
	concurrency  = 4
	windowSize   = 5 * time.Minute
)

// The statuses of an account.
const (
	StatusOK       = "ok"
	StatusAlerting = "alerting" // it has an open incident
)

// Metrics is what a snapshot reads about the accounts.
type Metrics interface {
	ListAccounts(ctx context.Context) ([]string, error)
	Summary(ctx context.Context, accountID string) (metrics.Account, error)
	// Minutes returns the minutes of an account that start in [from, to).
	Minutes(ctx context.Context, accountID string, from, to time.Time) ([]metrics.Minute, error)
}

// Incidents reads the incidents of an account, expired ones included.
type Incidents interface {
	Incidents(ctx context.Context, accountID string) ([]incidents.Incident, error)
}

// Snapshot is shared by every caller: it must not be modified.
type Snapshot struct {
	GeneratedAt time.Time
	Truncated   bool       // there are more than MaxAccounts accounts
	Accounts    []Account  // by account id, never nil
	Incidents   []Incident // open first, then newest first, never nil
}

// Account is one account of a snapshot.
type Account struct {
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
	// LastSeenAt and InactiveSeconds are null for an account with no time yet.
	LastSeenAt      *time.Time `json:"last_seen_at"`
	InactiveSeconds *int64     `json:"inactive_seconds"`
	EventsTotal     int        `json:"events_total"`
	OpenIncidents   int        `json:"open_incidents"`
	Window          Window     `json:"window"`
}

// Window is what an account did in the last complete minutes.
type Window struct {
	Minutes   int     `json:"minutes"`
	Total     int     `json:"total"`
	Errors    int     `json:"errors"`
	ErrorRate float64 `json:"error_rate"`
	P95MS     *int    `json:"p95_latency_ms"` // null without latencies; see metrics.Percentile
}

// Incident is one incident of a snapshot.
type Incident struct {
	ID         string     `json:"id"`
	AccountID  string     `json:"account_id"`
	RuleID     string     `json:"rule_id"`
	Severity   string     `json:"severity"`
	Status     string     `json:"status"`
	Summary    string     `json:"summary"`
	Value      float64    `json:"value"`
	OpenedAt   time.Time  `json:"opened_at"`
	ResolvedAt *time.Time `json:"resolved_at"` // null while open
}

// Reader serves snapshots from an in-process cache.
type Reader struct {
	metrics   Metrics
	incidents Incidents
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex // held during a build, so that there is one at a time
	last     *Snapshot  // the last good one
	failedAt time.Time  // of the last failed build, zero after a good one
	err      error      // of the last failed build
}

// New returns a reader of the two stores.
func New(m Metrics, i Incidents, logger *slog.Logger) *Reader {
	return &Reader{metrics: m, incidents: i, logger: logger, now: time.Now}
}

// Snapshot returns the current snapshot, at most 10s old, building it if needed.
// Callers that arrive during a build wait for it and share its result. If the
// rebuild fails, the last good snapshot is returned while it is under a minute
// old, and an error otherwise.
func (r *Reader) Snapshot(parent context.Context) (*Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.last != nil && now.Sub(r.last.GeneratedAt) < cacheTTL {
		return r.last, nil
	}
	if r.failedAt.IsZero() || now.Sub(r.failedAt) >= failBackoff {
		// A client that hangs up must not fail the build that others wait for.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), buildTimeout)
		defer cancel()
		snapshot, err := r.build(ctx, now.UTC().Truncate(time.Second))
		if err == nil {
			r.last, r.failedAt, r.err = snapshot, time.Time{}, nil
			return snapshot, nil
		}
		r.failedAt, r.err = r.now(), err
		r.logger.ErrorContext(ctx, "snapshot build failed", "error", err.Error())
	}
	if r.last != nil && r.now().Sub(r.last.GeneratedAt) < maxStale {
		return r.last, nil
	}
	return nil, r.err
}

// build reads every account, a few at a time. Any failure fails the whole
// snapshot: a partial one would show a troubled account as fine.
func (r *Reader) build(ctx context.Context, now time.Time) (*Snapshot, error) {
	ids, err := r.metrics.ListAccounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}
	s := &Snapshot{GeneratedAt: now, Truncated: len(ids) > MaxAccounts, Incidents: []Incident{}}
	ids = ids[:min(len(ids), MaxAccounts)]
	s.Accounts = make([]Account, len(ids))

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	found := make([][]Incident, len(ids))
	slots := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, id := range ids {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			var err error
			if s.Accounts[i], found[i], err = r.account(ctx, id, now); err != nil {
				cancel(fmt.Errorf("account %s: %w", id, err)) // the first cause is kept
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	for _, list := range found {
		s.Incidents = append(s.Incidents, list...)
	}
	slices.SortFunc(s.Incidents, compareIncidents)
	return s, nil
}

func (r *Reader) account(ctx context.Context, id string, now time.Time) (Account, []Incident, error) {
	summary, err := r.metrics.Summary(ctx, id)
	if err != nil {
		return Account{}, nil, err
	}
	end := now.Truncate(time.Minute)
	from := end.Add(-windowSize)
	minutes, err := r.metrics.Minutes(ctx, id, from, end)
	if err != nil {
		return Account{}, nil, err
	}
	stored, err := r.incidents.Incidents(ctx, id)
	if err != nil {
		return Account{}, nil, err
	}

	w := metrics.Aggregate(minutes, from, end)
	a := Account{
		AccountID: id, Status: StatusOK, EventsTotal: summary.EventsTotal,
		Window: Window{Minutes: int(windowSize / time.Minute), Total: w.Total, Errors: w.Errors, ErrorRate: w.ErrorRate},
	}
	if p95, ok := metrics.P95(w.Latency); ok {
		a.Window.P95MS = &p95
	}
	if idle, ok := metrics.Inactivity(summary.LastSeenAt, now); ok {
		seen, seconds := summary.LastSeenAt.UTC(), int64(idle/time.Second)
		a.LastSeenAt, a.InactiveSeconds = &seen, &seconds
	}

	var list []Incident
	for _, i := range stored {
		// An expired incident counts as absent: DynamoDB may delete it days later.
		if !i.ExpiresAt.After(now) {
			continue
		}
		out := Incident{
			ID: i.ID, AccountID: i.AccountID, RuleID: i.RuleID, Severity: string(i.Severity),
			Status: string(i.Status), Summary: i.Summary, Value: i.Value, OpenedAt: i.OpenedAt.UTC(),
		}
		if !i.ResolvedAt.IsZero() {
			at := i.ResolvedAt.UTC()
			out.ResolvedAt = &at
		}
		if i.Status == incidents.Open {
			a.Status = StatusAlerting
			a.OpenIncidents++
		}
		list = append(list, out)
	}
	return a, list, nil
}

// compareIncidents puts open incidents first, then the newest; ties are broken
// so that the order never changes between builds.
func compareIncidents(a, b Incident) int {
	rank := func(i Incident) int {
		if i.Status == string(incidents.Open) {
			return 0
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(rank(a), rank(b)),
		b.OpenedAt.Compare(a.OpenedAt),
		cmp.Compare(a.AccountID, b.AccountID),
		cmp.Compare(a.RuleID, b.RuleID),
	)
}
