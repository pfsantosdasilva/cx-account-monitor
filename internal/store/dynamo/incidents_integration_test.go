//go:build integration

package dynamo_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
)

func incident(id string, at time.Time) incidents.Incident {
	return incidents.Incident{
		ID: id, AccountID: "acct-test", RuleID: "error-rate", Severity: rules.High, Status: incidents.Open,
		Summary: "test summary", Value: 0.25, OpenedAt: at, ExpiresAt: at.Add(incidents.TTL),
	}
}

func write(ctx context.Context, t *testing.T, op func(context.Context, incidents.Incident) (bool, error),
	i incidents.Incident, want bool,
) {
	t.Helper()
	changed, err := op(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if changed != want {
		t.Fatalf("%s: changed = %v, want %v", i.ID, changed, want)
	}
}

func only(ctx context.Context, t *testing.T, store *dynamo.Incidents) incidents.Incident {
	t.Helper()
	got, err := store.Incidents(ctx, "acct-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("incidents = %+v, want one", got)
	}
	return got[0]
}

func TestConcurrentOpensOneWins(t *testing.T) {
	ctx, store := newIncidentStore(t)
	at := time.Now().UTC().Truncate(time.Second)
	var won atomic.Int32
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			changed, err := store.Open(ctx, incident("INC-test-"+string(rune('a'+n)), at))
			if err != nil {
				t.Error(err)
			}
			if changed {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d opens won, want 1", won.Load())
	}
	only(ctx, t, store)
}

func TestIncidentLifeCycle(t *testing.T) {
	ctx, store := newIncidentStore(t)
	// Times ahead of now are used for "later": the store compares with the
	// times it is given, not with the clock.
	at := time.Now().UTC().Truncate(time.Second)
	first := incident("INC-test-first", at)
	write(ctx, t, store.Open, first, true)
	if got := only(ctx, t, store); got != first {
		t.Fatalf("read %+v, want %+v", got, first)
	}

	other := first
	other.ID = "INC-test-other"
	write(ctx, t, store.Extend, other, false)
	first.ExpiresAt = first.ExpiresAt.Add(time.Hour)
	write(ctx, t, store.Extend, first, true)

	resolved := first
	resolved.Status, resolved.ResolvedAt = incidents.Resolved, at.Add(time.Minute)
	resolved.CooldownUntil = at.Add(31 * time.Minute)
	write(ctx, t, store.Resolve, resolved, true)
	write(ctx, t, store.Resolve, resolved, false)
	write(ctx, t, store.Extend, first, false)
	if got := only(ctx, t, store); got != resolved {
		t.Fatalf("read %+v, want %+v", got, resolved)
	}

	write(ctx, t, store.Open, incident("INC-test-early", at.Add(30*time.Minute)), false)
	second := incident("INC-test-second", at.Add(31*time.Minute))
	write(ctx, t, store.Open, second, true)
	// Equal to what was written: no resolved_at or cooldown_until left over.
	if got := only(ctx, t, store); got != second {
		t.Fatalf("read %+v, want %+v", got, second)
	}
}

func TestOpenReplacesExpired(t *testing.T) {
	ctx, store := newIncidentStore(t)
	at := time.Now().UTC().Truncate(time.Second)
	// The expiry is ahead of the clock, or DynamoDB Local could delete the item.
	old := incident("INC-test-old", at)
	old.ExpiresAt = at.Add(time.Hour)
	write(ctx, t, store.Open, old, true)
	write(ctx, t, store.Open, incident("INC-test-early", old.ExpiresAt.Add(-time.Second)), false)
	next := incident("INC-test-next", old.ExpiresAt)
	write(ctx, t, store.Open, next, true)
	if got := only(ctx, t, store); got != next {
		t.Fatalf("read %+v, want %+v", got, next)
	}
}
