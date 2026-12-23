package dynamo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type budgetFake struct {
	err   error
	calls []*dynamodb.UpdateItemInput
}

func (f *budgetFake) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.calls = append(f.calls, in)
	return &dynamodb.UpdateItemOutput{}, f.err
}

func TestBudgetReserve(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name     string
		n, limit int
		err      error
		ok       bool
		wantErr  bool
		calls    int
	}{
		{name: "reserved", n: 8, limit: 100, ok: true, calls: 1},
		{name: "the whole cap", n: 100, limit: 100, ok: true, calls: 1},
		{name: "day full", n: 8, limit: 100, err: &types.ConditionalCheckFailedException{}, calls: 1},
		{name: "more than the cap", n: 101, limit: 100},
		{name: "zero", n: 0, limit: 100, wantErr: true},
		{name: "negative", n: -1, limit: 100, wantErr: true},
		{name: "store error", n: 8, limit: 100, err: boom, wantErr: true, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &budgetFake{err: tt.err}
			at := time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC)
			ok, err := NewBudget(fake, "test-table").Reserve(context.Background(), at, tt.n, tt.limit)
			if ok != tt.ok || (err != nil) != tt.wantErr || len(fake.calls) != tt.calls {
				t.Fatalf("ok %v, err %v, %d calls", ok, err, len(fake.calls))
			}
		})
	}
}

func TestBudgetWrite(t *testing.T) {
	fake := &budgetFake{}
	at := time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC)
	if _, err := NewBudget(fake, "test-table").Reserve(context.Background(), at, 8, 100); err != nil {
		t.Fatal(err)
	}
	in := fake.calls[0]
	if got := stringAttr(in.Key, AttrPK); got != "BUDGET#2026-01-02" || stringAttr(in.Key, AttrSK) != "SIM" {
		t.Errorf("key %v", in.Key)
	}
	number := func(name string) string {
		v, _ := in.ExpressionAttributeValues[name].(*types.AttributeValueMemberN)
		if v == nil {
			return ""
		}
		return v.Value
	}
	expires := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).Unix()
	if number(":n") != "8" || number(":room") != "92" || number(":ttl") != num(expires).(*types.AttributeValueMemberN).Value {
		t.Errorf("values %v", in.ExpressionAttributeValues)
	}
	if aws.ToString(in.ConditionExpression) == "" {
		t.Error("no condition")
	}
}

func TestBudgetKeysDiffer(t *testing.T) {
	fake := &budgetFake{}
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, b := range []*Budget{NewBudget(fake, "test-table"), NewAnalyticsBudget(fake, "test-table")} {
		if _, err := b.Reserve(context.Background(), at, 1, 10); err != nil {
			t.Fatal(err)
		}
	}
	sim, analytics := stringAttr(fake.calls[0].Key, AttrSK), stringAttr(fake.calls[1].Key, AttrSK)
	if sim != "SIM" || analytics != "ANALYTICS" {
		t.Errorf("sort keys %q and %q", sim, analytics)
	}
}
