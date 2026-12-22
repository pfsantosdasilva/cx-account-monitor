package dynamo

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/bus"
)

// Items of the outbox, all in one partition so that one query returns them
// oldest first:
//
//	pk=OUTBOX sk=<at>#<event_id>
const pkOutbox = "OUTBOX"

// OutboxAPI is the subset of *dynamodb.Client used by Outbox.
type OutboxAPI interface {
	Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
}

// Outbox reads and empties the outbox of the single table. Events get there in
// the transaction of the change they describe (see Incidents.Open).
type Outbox struct {
	client OutboxAPI
	table  string
	now    func() time.Time
}

var _ bus.Outbox = (*Outbox)(nil)

// NewOutbox returns the outbox of table.
func NewOutbox(client OutboxAPI, table string) *Outbox {
	return &Outbox{client: client, table: table, now: time.Now}
}

func outboxSK(e bus.Event) string { return e.At.UTC().Format(lastSeenLayout) + "#" + e.ID }

func outboxItem(e bus.Event) map[string]types.AttributeValue {
	item := key(pkOutbox, outboxSK(e))
	item["event_id"] = str(e.ID)
	item["detail_type"] = str(e.DetailType)
	item["detail"] = str(string(e.Detail))
	item["at"] = str(e.At.UTC().Format(lastSeenLayout))
	item[AttrTTL] = num(e.At.Add(bus.TTL).Unix())
	return item
}

// Pending implements bus.Outbox. Expired events that DynamoDB has not deleted
// yet are left out by their sort key, so that they cannot hold up newer ones.
func (o *Outbox) Pending(ctx context.Context, limit int) ([]bus.Event, error) {
	out, err := o.client.Query(ctx, &dynamodb.QueryInput{
		TableName:                aws.String(o.table),
		KeyConditionExpression:   aws.String("#pk = :pk AND #sk > :expired"),
		ExpressionAttributeNames: map[string]string{"#pk": AttrPK, "#sk": AttrSK},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk":      str(pkOutbox),
			":expired": str(o.now().UTC().Add(-bus.TTL).Format(lastSeenLayout)),
		},
		ConsistentRead: aws.Bool(true),
		Limit:          aws.Int32(int32(limit)), //nolint:gosec // a small constant
	})
	if err != nil {
		return nil, fmt.Errorf("dynamodb query outbox: %w", err)
	}
	events := make([]bus.Event, 0, len(out.Items))
	for _, item := range out.Items {
		at, err := time.Parse(lastSeenLayout, stringAttr(item, "at"))
		if err != nil {
			return nil, fmt.Errorf("outbox item %s: %w", stringAttr(item, AttrSK), err)
		}
		events = append(events, bus.Event{
			ID:         stringAttr(item, "event_id"),
			DetailType: stringAttr(item, "detail_type"),
			Detail:     []byte(stringAttr(item, "detail")),
			At:         at,
		})
	}
	return events, nil
}

// Delete implements bus.Outbox.
func (o *Outbox) Delete(ctx context.Context, e bus.Event) error {
	_, err := o.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(o.table),
		Key:       key(pkOutbox, outboxSK(e)),
	})
	if err != nil {
		return fmt.Errorf("dynamodb delete outbox item: %w", err)
	}
	return nil
}
