//go:build integration

package dynamo_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
)

func TestConcurrentReservationsNeverPassTheCap(t *testing.T) {
	ctx, client, table := newTable(t)
	budget := dynamo.NewBudget(client, table)
	at := time.Now()
	var granted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := budget.Reserve(ctx, at, 7, 50)
			if err != nil {
				t.Error(err)
			}
			if ok {
				granted.Add(1)
			}
		}()
	}
	wg.Wait()
	if granted.Load() != 7 { // 7 x 7 = 49 of 50
		t.Fatalf("%d reservations granted, want 7", granted.Load())
	}
	// All or nothing: the last free event is still there, and another day is empty.
	for _, tt := range []struct {
		at   time.Time
		n    int
		want bool
	}{{at, 2, false}, {at, 1, true}, {at, 1, false}, {at.Add(24 * time.Hour), 50, true}} {
		if ok, err := budget.Reserve(ctx, tt.at, tt.n, 50); err != nil || ok != tt.want {
			t.Fatalf("Reserve(%d) = %v, %v, want %v", tt.n, ok, err, tt.want)
		}
	}
}
