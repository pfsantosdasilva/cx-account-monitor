package dynamo

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
)

type fakeIncidentsAPI struct {
	err     error
	items   []map[string]types.AttributeValue
	puts    []*dynamodb.TransactWriteItemsInput
	putErrs []error // returned by the first transactions, before err
	updates []*dynamodb.UpdateItemInput
}

func (f *fakeIncidentsAPI) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.puts = append(f.puts, in)
	if n := len(f.puts); n <= len(f.putErrs) {
		return &dynamodb.TransactWriteItemsOutput{}, f.putErrs[n-1]
	}
	return &dynamodb.TransactWriteItemsOutput{}, f.err
}

func (f *fakeIncidentsAPI) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.updates = append(f.updates, in)
	return &dynamodb.UpdateItemOutput{}, f.err
}

func (f *fakeIncidentsAPI) Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	return &dynamodb.QueryOutput{Items: f.items}, f.err
}

func TestIncidentWriteResults(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		err     error
		changed bool
		wantErr error
	}{
		{name: "written", changed: true},
		{name: "condition failed", err: &types.ConditionalCheckFailedException{}},
		{name: "failure", err: boom, wantErr: boom},
	}
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	i := incidents.Incident{ID: "INC-test", AccountID: "acct-test", RuleID: "error-rate", OpenedAt: at, ExpiresAt: at}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeIncidentsAPI{err: tt.err}
			store := NewIncidents(api, "table")
			for name, write := range map[string]func(context.Context, incidents.Incident) (bool, error){
				"resolve": store.Resolve, "extend": store.Extend,
			} {
				changed, err := write(t.Context(), i)
				if changed != tt.changed || !errors.Is(err, tt.wantErr) {
					t.Errorf("%s = %v, %v", name, changed, err)
				}
			}
			if len(api.updates) != 2 {
				t.Fatalf("%d updates", len(api.updates))
			}
			// DynamoDB rejects a placeholder that no expression uses.
			for _, u := range api.updates {
				expressions := *u.UpdateExpression + " " + *u.ConditionExpression
				for name := range u.ExpressionAttributeNames {
					if !strings.Contains(expressions, name) {
						t.Errorf("unused name %s", name)
					}
				}
				for value := range u.ExpressionAttributeValues {
					if !strings.Contains(expressions, value) {
						t.Errorf("unused value %s", value)
					}
				}
			}
		})
	}
}

func TestIncidentsRead(t *testing.T) {
	tests := []struct {
		name    string
		item    map[string]types.AttributeValue
		wantErr string
	}{
		{name: "open", item: map[string]types.AttributeValue{"incident_id": str("INC-test")}},
		{name: "bad time", item: map[string]types.AttributeValue{"opened_at": str("yesterday")}, wantErr: "opened_at"},
		{name: "bad value", item: map[string]types.AttributeValue{"value": &types.AttributeValueMemberN{Value: "x"}}, wantErr: "value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeIncidentsAPI{items: []map[string]types.AttributeValue{tt.item}}
			got, err := NewIncidents(api, "table").Incidents(t.Context(), "acct-test")
			if tt.wantErr == "" {
				if err != nil || len(got) != 1 || got[0].ID != "INC-test" {
					t.Fatalf("got %+v, %v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	boom := errors.New("boom")
	if _, err := NewIncidents(&fakeIncidentsAPI{err: boom}, "table").Incidents(t.Context(), "acct-test"); !errors.Is(err, boom) {
		t.Errorf("query err = %v", err)
	}
}

func TestOpenTransaction(t *testing.T) {
	boom := errors.New("boom")
	refused := canceled(conditionFailed, "None")
	conflict := canceled(transactionConflict, "None")
	tests := []struct {
		name      string
		firstErrs []error
		err       error
		changed   bool
		wantErr   error
		calls     int
	}{
		{name: "opened", changed: true, calls: 1},
		{name: "refused by the condition", err: refused, calls: 1},
		{name: "conflict then opened", firstErrs: []error{conflict}, changed: true, calls: 2},
		{name: "conflict then refused", firstErrs: []error{conflict}, err: refused, calls: 2},
		{name: "conflict keeps happening", err: conflict, wantErr: conflict, calls: conflictAttempts},
		{name: "conflict on the outbox item", err: canceled("None", transactionConflict), calls: conflictAttempts},
		{name: "outbox condition is not a refusal", err: canceled("None", conditionFailed), calls: 1},
		{name: "failure", err: boom, wantErr: boom, calls: 1},
	}
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	i := incidents.Incident{ID: "INC-test", AccountID: "acct-test", RuleID: "error-rate", OpenedAt: at, ExpiresAt: at}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeIncidentsAPI{putErrs: tt.firstErrs, err: tt.err}
			changed, err := NewIncidents(api, "table").Open(t.Context(), i)
			failed := !tt.changed && !errors.Is(tt.err, refused)
			if changed != tt.changed || (err != nil) != failed || len(api.puts) != tt.calls {
				t.Fatalf("changed = %v, err = %v, calls = %d", changed, err, len(api.puts))
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v", err)
			}
			items := api.puts[0].TransactItems
			if len(items) != 2 || stringAttr(items[0].Put.Item, AttrPK) != "INC#acct-test" || items[0].Put.ConditionExpression == nil {
				t.Fatalf("items %+v", items)
			}
			outbox := items[1].Put.Item
			if stringAttr(outbox, AttrPK) != pkOutbox ||
				stringAttr(outbox, AttrSK) != "2026-01-02T10:00:00.000000000Z#INC-test:incident.detected" ||
				intAttr(outbox, AttrTTL) != int(at.Add(24*time.Hour).Unix()) {
				t.Fatalf("outbox item %+v", outbox)
			}
		})
	}
}
