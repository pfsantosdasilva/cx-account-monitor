package incidents

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

var (
	now     = time.Date(2026, 1, 2, 10, 0, 30, 0, time.UTC)
	errBoom = errors.New("boom")
)

// errorRule is breached above 50% errors, judged from 10 events.
var errorRule = rules.Rule{
	ID: "error-rate", Type: rules.ErrorRate, Threshold: 0.5, WindowMinutes: 5, MinEvents: 10, Severity: rules.High,
}

type fakeMetrics struct {
	accounts []string
	minutes  []metrics.Minute
	fail     string // account whose reads fail
	listErr  error
	from, to time.Time
	reads    int // of minutes
	onRead   func()
}

func (f *fakeMetrics) ListAccounts(context.Context) ([]string, error) { return f.accounts, f.listErr }

func (f *fakeMetrics) Summary(_ context.Context, id string) (metrics.Account, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if id == f.fail {
		return metrics.Account{}, errBoom
	}
	return metrics.Account{AccountID: id, EventsTotal: 100, LastSeenAt: now}, nil
}

func (f *fakeMetrics) Minutes(_ context.Context, _ string, from, to time.Time) ([]metrics.Minute, error) {
	f.reads++
	f.from, f.to = from, to
	return f.minutes, nil
}

type fakeStore struct {
	existing                   []Incident
	lost                       bool // every write loses its race
	err                        error
	opened, resolved, extended []Incident
}

func (f *fakeStore) Incidents(context.Context, string) ([]Incident, error) { return f.existing, nil }

func (f *fakeStore) write(to *[]Incident, i Incident) (bool, error) {
	*to = append(*to, i)
	return !f.lost && f.err == nil, f.err
}

func (f *fakeStore) Open(_ context.Context, i Incident) (bool, error) { return f.write(&f.opened, i) }
func (f *fakeStore) Resolve(_ context.Context, i Incident) (bool, error) {
	return f.write(&f.resolved, i)
}
func (f *fakeStore) Extend(_ context.Context, i Incident) (bool, error) {
	return f.write(&f.extended, i)
}

// traffic is one complete minute with the given errors out of total.
func traffic(total, errs int) []metrics.Minute {
	return []metrics.Minute{{Minute: metrics.MinuteKey(now.Add(-time.Minute)), Total: total, Errors: errs}}
}

func evaluator(m *fakeMetrics, s *fakeStore) *Evaluator {
	return &Evaluator{
		Rules: []rules.Rule{errorRule}, Cooldown: 30 * time.Minute, Metrics: m, Store: s,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return now.Add(400 * time.Millisecond) },
	}
}

func TestTransitions(t *testing.T) {
	breached, healthy, unknown := traffic(20, 20), traffic(20, 0), traffic(3, 3)
	open := func(left time.Duration) []Incident {
		return []Incident{{
			ID: "INC-old", AccountID: "acct-test", RuleID: "error-rate", Status: Open, ExpiresAt: now.Add(left),
		}}
	}
	resolved := func(cooldown time.Duration) []Incident {
		i := open(TTL)
		i[0].Status, i[0].CooldownUntil = Resolved, now.Add(cooldown)
		return i
	}
	tests := []struct {
		name     string
		minutes  []metrics.Minute
		existing []Incident
		lost     bool
		want     Counts
		writes   [3]int // opened, resolved, extended
	}{
		{name: "breached, none: open", minutes: breached, want: Counts{Opened: 1}, writes: [3]int{1, 0, 0}},
		{name: "breached, open", minutes: breached, existing: open(TTL)},
		{name: "breached, open, half the ttl left", minutes: breached, existing: open(TTL / 2)},
		{name: "breached, open, under half: extend", minutes: breached, existing: open(TTL/2 - time.Second), writes: [3]int{0, 0, 1}},
		{name: "breached, cooling down", minutes: breached, existing: resolved(time.Second), want: Counts{Suppressed: 1}},
		{name: "breached, cooldown exactly over", minutes: breached, existing: resolved(0), want: Counts{Opened: 1}, writes: [3]int{1, 0, 0}},
		{name: "breached, expiring now", minutes: breached, existing: open(0), want: Counts{Opened: 1}, writes: [3]int{1, 0, 0}},
		{name: "healthy, open: resolve", minutes: healthy, existing: open(time.Second), want: Counts{Resolved: 1}, writes: [3]int{0, 1, 0}},
		{name: "healthy, expired", minutes: healthy, existing: open(0)},
		{name: "healthy, none", minutes: healthy},
		{name: "healthy, resolved", minutes: healthy, existing: resolved(time.Hour)},
		{name: "insufficient, none", minutes: unknown},
		{name: "insufficient, open", minutes: unknown, existing: open(time.Second)},
		{name: "insufficient, resolved", minutes: unknown, existing: resolved(0)},
		{name: "lost open", minutes: breached, lost: true, writes: [3]int{1, 0, 0}},
		{name: "lost resolve", minutes: healthy, existing: open(TTL), lost: true, writes: [3]int{0, 1, 0}},
		{name: "lost extend", minutes: breached, existing: open(time.Second), lost: true, writes: [3]int{0, 0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeMetrics{accounts: []string{"acct-test"}, minutes: tt.minutes}
			s := &fakeStore{existing: tt.existing, lost: tt.lost}
			got, err := evaluator(m, s).Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tt.want.Accounts = 1
			if got != tt.want {
				t.Errorf("counts = %+v, want %+v", got, tt.want)
			}
			if writes := [3]int{len(s.opened), len(s.resolved), len(s.extended)}; writes != tt.writes {
				t.Errorf("writes = %v, want %v", writes, tt.writes)
			}
		})
	}
}

func TestWrittenIncidents(t *testing.T) {
	m := &fakeMetrics{accounts: []string{"acct-test"}, minutes: traffic(20, 20)}
	s := &fakeStore{}
	e := evaluator(m, s)
	if _, err := e.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	i := s.opened[0]
	if i.ID != newID("acct-test", "error-rate", now) || i.Status != Open || i.Severity != rules.High ||
		i.Value != 1 || i.Summary == "" || !i.OpenedAt.Equal(now) || !i.ExpiresAt.Equal(now.Add(TTL)) {
		t.Fatalf("opened %+v", i)
	}
	end := now.Truncate(time.Minute)
	if !m.from.Equal(end.Add(-5*time.Minute)) || !m.to.Equal(end) {
		t.Fatalf("minutes read from %s to %s", m.from, m.to)
	}

	s.existing, m.minutes = []Incident{i}, traffic(20, 0)
	if _, err := e.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := s.resolved[0]
	if r.ID != i.ID || r.Status != Resolved || !r.ResolvedAt.Equal(now) ||
		!r.CooldownUntil.Equal(now.Add(30*time.Minute)) || !r.ExpiresAt.Equal(now.Add(TTL)) {
		t.Fatalf("resolved %+v", r)
	}
}

func TestNoWindowReadsNoMinutes(t *testing.T) {
	m := &fakeMetrics{accounts: []string{"acct-test"}}
	e := evaluator(m, &fakeStore{})
	e.Rules = []rules.Rule{{ID: "inactivity", Type: rules.Inactivity, Threshold: 15, MinEvents: 1}}
	if _, err := e.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m.reads != 0 {
		t.Fatalf("%d reads of minutes, want none", m.reads)
	}
}

func TestFailures(t *testing.T) {
	m := &fakeMetrics{accounts: []string{"acct-a", "acct-b", "acct-c"}, minutes: traffic(20, 20), fail: "acct-b"}
	got, err := evaluator(m, &fakeStore{}).Run(t.Context())
	if want := (Counts{Accounts: 3, Opened: 2, Failed: 1}); got != want || !errors.Is(err, errBoom) {
		t.Errorf("one failing account: %+v, %v", got, err)
	}

	got, err = evaluator(m, &fakeStore{err: errBoom}).Run(t.Context())
	if want := (Counts{Accounts: 3, Failed: 3}); got != want || !errors.Is(err, errBoom) {
		t.Errorf("failing writes: %+v, %v", got, err)
	}

	if _, err := evaluator(&fakeMetrics{listErr: errBoom}, &fakeStore{}).Run(t.Context()); !errors.Is(err, errBoom) {
		t.Errorf("listing: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	m.fail, m.onRead = "", cancel
	got, err = evaluator(m, &fakeStore{}).Run(ctx)
	if got.Accounts != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %+v, %v", got, err)
	}
}

func TestNewID(t *testing.T) {
	long := strings.Repeat("a", 100)
	id := newID(long, "error-rate", now)
	if len(id) > 100 || !strings.HasPrefix(id, "INC-") {
		t.Fatalf("id %q", id)
	}
	if id != newID(long, "error-rate", now.In(time.FixedZone("x", 3600))) {
		t.Error("not deterministic")
	}
	others := []string{
		newID(long, "error-rate", now.Add(time.Second)),
		newID(long, "latency-p95", now),
		newID(long[1:], "error-rate", now),
	}
	for _, other := range others {
		if other == id {
			t.Errorf("same id %q for different incidents", id)
		}
	}
	if newID("ab", "c", now) == newID("a", "bc", now) {
		t.Error("ambiguous separator")
	}
}
