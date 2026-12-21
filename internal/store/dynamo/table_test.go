package dynamo

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type fakeTable struct {
	createErr, ttlErr error
	ttlCalls          int
}

func (f *fakeTable) CreateTable(context.Context, *dynamodb.CreateTableInput, ...func(*dynamodb.Options)) (*dynamodb.CreateTableOutput, error) {
	return &dynamodb.CreateTableOutput{}, f.createErr
}

func (f *fakeTable) UpdateTimeToLive(context.Context, *dynamodb.UpdateTimeToLiveInput, ...func(*dynamodb.Options)) (*dynamodb.UpdateTimeToLiveOutput, error) {
	f.ttlCalls++
	return &dynamodb.UpdateTimeToLiveOutput{}, f.ttlErr
}

func TestEnsureTable(t *testing.T) {
	tests := []struct {
		name     string
		fake     fakeTable
		wantErr  bool
		ttlCalls int
	}{
		{name: "creates", ttlCalls: 1},
		{name: "already exists", fake: fakeTable{createErr: &types.ResourceInUseException{}}, ttlCalls: 1},
		{name: "ttl unsupported", fake: fakeTable{ttlErr: errors.New("unsupported")}, ttlCalls: 1},
		{name: "create fails", fake: fakeTable{createErr: errors.New("down")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.fake
			err := EnsureTable(t.Context(), &f, "test-table")
			if (err != nil) != tt.wantErr || f.ttlCalls != tt.ttlCalls {
				t.Fatalf("err = %v, ttl calls = %d", err, f.ttlCalls)
			}
		})
	}
}
