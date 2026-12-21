package dynamo

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

// Window aggregates the minutes of an account that start in [from, to). Only
// those items are read. The read is eventually consistent: an event counted a
// moment ago may be missing until the next evaluation.
func (m *Metrics) Window(ctx context.Context, accountID string, from, to time.Time) (metrics.Window, error) {
	first, last := ceilMinute(from), ceilMinute(to).Add(-time.Minute)
	var minutes []metrics.Minute
	// DynamoDB rejects a BETWEEN whose bounds are reversed.
	if !first.After(last) {
		pages := dynamodb.NewQueryPaginator(m.client, &dynamodb.QueryInput{
			TableName:              aws.String(m.table),
			KeyConditionExpression: aws.String(AttrPK + " = :pk AND " + AttrSK + " BETWEEN :first AND :last"),
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":pk":    str(prefixAccount + accountID),
				":first": str(prefixMinute + metrics.MinuteKey(first)),
				":last":  str(prefixMinute + metrics.MinuteKey(last)),
			},
		})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				return metrics.Window{}, fmt.Errorf("dynamodb query window: %w", err)
			}
			for _, item := range page.Items {
				minutes = append(minutes, minuteOf(accountID, item))
			}
		}
	}
	return metrics.Aggregate(minutes, from, to), nil
}

// ceilMinute is the start of the first minute that does not start before t.
func ceilMinute(t time.Time) time.Time {
	floor := t.Truncate(time.Minute)
	if floor.Before(t) {
		return floor.Add(time.Minute)
	}
	return floor
}

// Summary returns the all-time summary of an account. An unknown account gives
// a zero summary.
func (m *Metrics) Summary(ctx context.Context, accountID string) (metrics.Account, error) {
	out, err := m.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(m.table),
		Key:       key(prefixAccount+accountID, skMeta),
	})
	if err != nil {
		return metrics.Account{AccountID: accountID}, fmt.Errorf("dynamodb get summary: %w", err)
	}
	return summaryOf(accountID, out.Item)
}

// ListAccounts returns the ids of the accounts that have a summary, in order,
// including those that stopped sending. It reads the index, which is updated
// asynchronously, so a brand new account may show up a moment later.
func (m *Metrics) ListAccounts(ctx context.Context) ([]string, error) {
	var ids []string
	pages := dynamodb.NewQueryPaginator(m.client, &dynamodb.QueryInput{
		TableName:                 aws.String(m.table),
		IndexName:                 aws.String(IndexGSI1),
		KeyConditionExpression:    aws.String(AttrGSI1PK + " = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(gsiAccounts)},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb list accounts: %w", err)
		}
		for _, item := range page.Items {
			ids = append(ids, stringAttr(item, AttrGSI1SK))
		}
	}
	return ids, nil
}
