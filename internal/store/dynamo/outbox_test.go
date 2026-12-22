package dynamo

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/bus"
)

type fakeOutboxAPI struct {
	items []map[string]types.AttributeValue
	err   error
}

func (f *fakeOutboxAPI) Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	return &dynamodb.QueryOutput{Items: f.items}, f.err
}

func (f *fakeOutboxAPI) DeleteItem(context.Context, *dynamodb.DeleteItemInput, ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	return &dynamodb.DeleteItemOutput{}, f.err
}

func TestOutboxErrors(t *testing.T) {
	boom := errors.New("boom")
	failing := NewOutbox(&fakeOutboxAPI{err: boom}, "table")
	if _, err := failing.Pending(t.Context(), 1); !errors.Is(err, boom) {
		t.Errorf("pending err = %v", err)
	}
	if err := failing.Delete(t.Context(), bus.Event{}); !errors.Is(err, boom) {
		t.Errorf("delete err = %v", err)
	}
	bad := NewOutbox(&fakeOutboxAPI{items: []map[string]types.AttributeValue{{"at": str("yesterday")}}}, "table")
	if _, err := bad.Pending(t.Context(), 1); err == nil {
		t.Error("want an error for a bad time")
	}
}
