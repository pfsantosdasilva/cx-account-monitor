package dynamo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeReadAPI struct {
	MetricsAPI
	queries []*dynamodb.QueryInput
	err     error
}

func (f *fakeReadAPI) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.queries = append(f.queries, in)
	return &dynamodb.QueryOutput{}, f.err
}

func (f *fakeReadAPI) GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return &dynamodb.GetItemOutput{}, f.err
}

func TestWindowQueryBounds(t *testing.T) {
	base := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		from, to    time.Time
		first, last string // empty: no query
	}{
		{"whole minutes", base, base.Add(3 * time.Minute), "MIN#2026-01-02T10:00", "MIN#2026-01-02T10:02"},
		{"inside minutes", base.Add(time.Second), base.Add(3*time.Minute + time.Second), "MIN#2026-01-02T10:01", "MIN#2026-01-02T10:03"},
		{"empty range", base, base, "", ""},
		{"no minute starts inside", base.Add(time.Second), base.Add(2 * time.Second), "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeReadAPI{}
			w, err := NewMetrics(api, "table").Window(t.Context(), "acct-test", tt.from, tt.to)
			if err != nil || w.Total != 0 {
				t.Fatalf("window = %+v, err = %v", w, err)
			}
			if tt.first == "" {
				if len(api.queries) != 0 {
					t.Fatalf("%d queries, want none", len(api.queries))
				}
				return
			}
			values := api.queries[0].ExpressionAttributeValues
			first := values[":first"].(*types.AttributeValueMemberS).Value
			last := values[":last"].(*types.AttributeValueMemberS).Value
			if first != tt.first || last != tt.last {
				t.Fatalf("between %s and %s, want %s and %s", first, last, tt.first, tt.last)
			}
		})
	}
}

func TestReadErrors(t *testing.T) {
	boom := errors.New("boom")
	store := NewMetrics(&fakeReadAPI{err: boom}, "table")
	now := time.Now()
	if _, err := store.Window(t.Context(), "acct-test", now.Add(-time.Hour), now); !errors.Is(err, boom) {
		t.Errorf("Window err = %v", err)
	}
	if _, err := store.Summary(t.Context(), "acct-test"); !errors.Is(err, boom) {
		t.Errorf("Summary err = %v", err)
	}
	if _, err := store.ListAccounts(t.Context()); !errors.Is(err, boom) {
		t.Errorf("ListAccounts err = %v", err)
	}
}
