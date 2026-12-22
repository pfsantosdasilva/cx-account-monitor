package dynamo

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

// queryConcurrency bounds the per-account queries running at once.
const queryConcurrency = 4

// TopErrors ranks the accounts by errors over the UTC days of from to to, both
// included, from the daily rollups; see metrics.RankByErrors for the order and
// the limit. Accounts without events in the range are left out. The reads are
// eventually consistent.
func (m *Metrics) TopErrors(ctx context.Context, from, to time.Time, limit int) ([]metrics.AccountErrors, error) {
	first, last := metrics.DayKey(from), metrics.DayKey(to)
	// DynamoDB rejects a BETWEEN whose bounds are reversed.
	if first > last {
		return nil, fmt.Errorf("top errors: %s is after %s", first, last)
	}
	ids, err := m.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		entries []metrics.AccountErrors
		slots   = make(chan struct{}, queryConcurrency)
	)
	for _, id := range ids {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			days, err := m.days(ctx, id, first, last)
			if err != nil {
				cancel(err) // the first failure stops the others
				return
			}
			mu.Lock()
			defer mu.Unlock()
			entries = append(entries, days...)
		})
	}
	wg.Wait()
	// A partial ranking would be a wrong one.
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("top errors: %w", err)
	}
	return metrics.RankByErrors(entries, limit), nil
}

// days returns one entry per day item of an account in [first, last].
func (m *Metrics) days(ctx context.Context, accountID, first, last string) ([]metrics.AccountErrors, error) {
	var days []metrics.AccountErrors
	pages := dynamodb.NewQueryPaginator(m.client, &dynamodb.QueryInput{
		TableName:              aws.String(m.table),
		KeyConditionExpression: aws.String(AttrPK + " = :pk AND " + AttrSK + " BETWEEN :first AND :last"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk":    str(prefixAccount + accountID),
			":first": str(prefixDay + first),
			":last":  str(prefixDay + last),
		},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb query days: %w", err)
		}
		for _, item := range page.Items {
			days = append(days, metrics.AccountErrors{
				AccountID: accountID, Errors: intAttr(item, "errors"), Total: intAttr(item, "total"),
			})
		}
	}
	return days, nil
}
