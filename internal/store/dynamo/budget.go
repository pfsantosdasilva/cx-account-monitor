package dynamo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Items of the daily budget of the scheduled simulator:
//
//	pk=BUDGET#<day> sk=SIM    events reserved on one UTC day
const (
	prefixBudget = "BUDGET#"
	skBudget     = "SIM"
	// budgetTTL is counted from the start of the day: the item goes 2 days
	// after its day is over.
	budgetTTL = 3 * 24 * time.Hour
)

// BudgetAPI is the subset of *dynamodb.Client used by Budget.
type BudgetAPI interface {
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
}

// Budget caps how many events may be sent on a UTC day.
type Budget struct {
	client BudgetAPI
	table  string
}

// NewBudget returns the budget kept in table.
func NewBudget(client BudgetAPI, table string) *Budget {
	return &Budget{client: client, table: table}
}

// Reserve takes n events from the budget of the UTC day of at, all or nothing:
// false means the day's total would pass limit. The check and the addition are
// one conditional write, so concurrent runs cannot pass it together.
func (b *Budget) Reserve(ctx context.Context, at time.Time, n, limit int) (bool, error) {
	if n <= 0 {
		return false, fmt.Errorf("reserve %d events: must be positive", n)
	}
	// The condition below lets the first write of a day through, whatever n is.
	if n > limit {
		return false, nil
	}
	day := at.UTC().Truncate(24 * time.Hour)
	_, err := b.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                aws.String(b.table),
		Key:                      key(prefixBudget+day.Format(time.DateOnly), skBudget),
		UpdateExpression:         aws.String("ADD #used :n SET #ttl = :ttl"),
		ConditionExpression:      aws.String("attribute_not_exists(#used) OR #used <= :room"),
		ExpressionAttributeNames: map[string]string{"#used": "used", "#ttl": AttrTTL},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":n":    num(int64(n)),
			":room": num(int64(limit - n)),
			":ttl":  num(day.Add(budgetTTL).Unix()),
		},
	})
	var full *types.ConditionalCheckFailedException
	switch {
	case errors.As(err, &full):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("dynamodb reserve budget: %w", err)
	}
	return true, nil
}
