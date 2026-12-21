package dynamo

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

type fakeMetricsAPI struct {
	MetricsAPI
	transactErr, updateErr error
	firstErrs              []error // returned by the first calls, before transactErr
	transacts, updates     int
}

func (f *fakeMetricsAPI) TransactWriteItems(context.Context, *dynamodb.TransactWriteItemsInput, ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.transacts++
	if f.transacts <= len(f.firstErrs) {
		return &dynamodb.TransactWriteItemsOutput{}, f.firstErrs[f.transacts-1]
	}
	return &dynamodb.TransactWriteItemsOutput{}, f.transactErr
}

func (f *fakeMetricsAPI) UpdateItem(context.Context, *dynamodb.UpdateItemInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.updates++
	return &dynamodb.UpdateItemOutput{}, f.updateErr
}

func canceled(codes ...string) error {
	e := &types.TransactionCanceledException{}
	for _, c := range codes {
		e.CancellationReasons = append(e.CancellationReasons, types.CancellationReason{Code: aws.String(c)})
	}
	return e
}

func TestRecordErrors(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name        string
		firstErrs   []error
		transacts   int // 0 means 1
		transactErr error
		updateErr   error
		duplicate   bool
		failed      bool
		updates     int
	}{
		{name: "new event", updates: 1},
		{name: "marker exists", transactErr: canceled(conditionFailed, "None", "None"), duplicate: true, updates: 1},
		{name: "conflict keeps happening", transactErr: canceled("None", "TransactionConflict", "None"), failed: true, transacts: conflictAttempts},
		{name: "conflict then success", firstErrs: []error{canceled("None", "TransactionConflict", "None")}, updates: 1, transacts: 2},
		{name: "conflict then duplicate", firstErrs: []error{canceled("None", "None", "TransactionConflict")}, transactErr: canceled(conditionFailed, "None", "None"), duplicate: true, updates: 1, transacts: 2},
		{name: "unavailable", transactErr: boom, failed: true},
		{name: "older than last seen", updateErr: &types.ConditionalCheckFailedException{}, updates: 1},
		{name: "last seen fails", updateErr: boom, failed: true, updates: 1},
		{name: "last seen fails on a duplicate", transactErr: canceled(conditionFailed), updateErr: boom, failed: true, updates: 1},
	}
	event := telemetry.Event{
		EventID: "tel-test-1", AccountID: "acct-test", Type: telemetry.TypeLogin,
		Status: telemetry.StatusOK, OccurredAt: "2026-01-02T03:04:05Z",
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeMetricsAPI{firstErrs: tt.firstErrs, transactErr: tt.transactErr, updateErr: tt.updateErr}
			duplicate, err := NewMetrics(api, "table").Record(context.Background(), event)
			if duplicate != tt.duplicate || (err != nil) != tt.failed || api.updates != tt.updates {
				t.Fatalf("duplicate=%v err=%v updates=%d", duplicate, err, api.updates)
			}
			if want := max(tt.transacts, 1); api.transacts != want {
				t.Fatalf("transactions = %d, want %d", api.transacts, want)
			}
		})
	}
}

func TestRecordConflictRetryStopsOnCancel(t *testing.T) {
	api := &fakeMetricsAPI{transactErr: canceled("None", "TransactionConflict", "None")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	event := telemetry.Event{
		EventID: "tel-test-2", AccountID: "acct-test", Type: telemetry.TypeLogin,
		Status: telemetry.StatusOK, OccurredAt: "2026-01-02T03:04:05Z",
	}
	if _, err := NewMetrics(api, "table").Record(ctx, event); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
