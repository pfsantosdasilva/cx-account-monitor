package dynamo

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeTable struct {
	createErr, ttlErr, describeErr, updateErr error
	// statuses are returned by successive DescribeTable calls, the last one
	// repeating; empty means no index.
	statuses                     []types.IndexStatus
	ttlCalls, describes, updates int
}

func (f *fakeTable) CreateTable(context.Context, *dynamodb.CreateTableInput, ...func(*dynamodb.Options)) (*dynamodb.CreateTableOutput, error) {
	return &dynamodb.CreateTableOutput{}, f.createErr
}

func (f *fakeTable) DescribeTable(context.Context, *dynamodb.DescribeTableInput, ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error) {
	f.describes++
	table := &types.TableDescription{}
	if len(f.statuses) > 0 {
		if s := f.statuses[min(f.describes, len(f.statuses))-1]; s != "" {
			table.GlobalSecondaryIndexes = []types.GlobalSecondaryIndexDescription{{IndexName: aws.String(IndexGSI1), IndexStatus: s}}
		}
	}
	return &dynamodb.DescribeTableOutput{Table: table}, f.describeErr
}

func (f *fakeTable) UpdateTable(context.Context, *dynamodb.UpdateTableInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateTableOutput, error) {
	f.updates++
	return &dynamodb.UpdateTableOutput{}, f.updateErr
}

func (f *fakeTable) UpdateTimeToLive(context.Context, *dynamodb.UpdateTimeToLiveInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateTimeToLiveOutput, error) {
	f.ttlCalls++
	return &dynamodb.UpdateTimeToLiveOutput{}, f.ttlErr
}

func TestEnsureTable(t *testing.T) {
	exists := &types.ResourceInUseException{}
	active := types.IndexStatusActive
	tests := []struct {
		name     string
		fake     fakeTable
		wantErr  bool
		ttlCalls int
		updates  int
	}{
		{name: "creates", ttlCalls: 1},
		{name: "already exists", fake: fakeTable{createErr: exists, statuses: []types.IndexStatus{active}}, ttlCalls: 1},
		{name: "adds the index", fake: fakeTable{createErr: exists, statuses: []types.IndexStatus{"", types.IndexStatusCreating, active}}, ttlCalls: 1, updates: 1},
		{name: "index added by another setup", fake: fakeTable{createErr: exists, updateErr: exists, statuses: []types.IndexStatus{"", active}}, ttlCalls: 1, updates: 1},
		{name: "cannot add the index", fake: fakeTable{createErr: exists, updateErr: errors.New("down")}, wantErr: true, updates: 1},
		{name: "describe fails", fake: fakeTable{createErr: exists, describeErr: errors.New("down")}, wantErr: true},
		{name: "ttl unsupported", fake: fakeTable{ttlErr: errors.New("unsupported")}, ttlCalls: 1},
		{name: "create fails", fake: fakeTable{createErr: errors.New("down")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.fake
			err := EnsureTable(t.Context(), &f, "test-table")
			if (err != nil) != tt.wantErr || f.ttlCalls != tt.ttlCalls || f.updates != tt.updates {
				t.Fatalf("err = %v, ttl calls = %d, updates = %d", err, f.ttlCalls, f.updates)
			}
		})
	}
}

func TestEnsureTableStopsWaitingOnCancel(t *testing.T) {
	f := &fakeTable{createErr: &types.ResourceInUseException{}, statuses: []types.IndexStatus{types.IndexStatusCreating}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := EnsureTable(ctx, f, "test-table"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
