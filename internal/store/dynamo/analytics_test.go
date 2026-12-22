package dynamo

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// fakeAnalyticsAPI lists accounts from the index; the day queries fail with
// dayErr.
type fakeAnalyticsAPI struct {
	MetricsAPI
	accounts        int
	dayErr          error
	running, maxRun atomic.Int32
}

func (f *fakeAnalyticsAPI) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	out := &dynamodb.QueryOutput{}
	if in.IndexName != nil {
		for i := range f.accounts {
			out.Items = append(out.Items, map[string]types.AttributeValue{AttrGSI1SK: str(fmt.Sprintf("acct-%02d", i))})
		}
		return out, nil
	}
	now := f.running.Add(1)
	defer f.running.Add(-1)
	for {
		old := f.maxRun.Load()
		if now <= old || f.maxRun.CompareAndSwap(old, now) {
			break
		}
	}
	time.Sleep(time.Millisecond)
	out.Items = []map[string]types.AttributeValue{{"total": num(2), "errors": num(1)}}
	return out, f.dayErr
}

func TestTopErrors(t *testing.T) {
	boom := errors.New("boom")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	now := time.Now().UTC()
	tests := []struct {
		name    string
		ctx     context.Context
		from    time.Time
		dayErr  error
		want    int
		wantErr error
		failed  bool
	}{
		{name: "every account", ctx: context.Background(), from: now, want: 20},
		{name: "a query fails", ctx: context.Background(), from: now, dayErr: boom, failed: true, wantErr: boom},
		{name: "cancelled", ctx: cancelled, from: now, failed: true, wantErr: context.Canceled},
		{name: "reversed range", ctx: context.Background(), from: now.AddDate(0, 0, 1), failed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAnalyticsAPI{accounts: 20, dayErr: tt.dayErr}
			got, err := NewMetrics(api, "table").TopErrors(tt.ctx, tt.from, now, 0)
			if (err != nil) != tt.failed || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) || len(got) != tt.want {
				t.Fatalf("got %d accounts, err = %v", len(got), err)
			}
			if n := api.maxRun.Load(); n > queryConcurrency {
				t.Fatalf("%d queries at once", n)
			}
		})
	}
}
