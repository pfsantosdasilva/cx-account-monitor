package dynamo

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Items of the metrics:
//
//	pk=EVT#<event_id>    sk=EVT               dedupe marker
//	pk=ACCT#<account_id> sk=MIN#<minute>      counts of one minute
//	pk=ACCT#<account_id> sk=META              events_total, last_seen_at
//	pk=ACCT#<account_id> sk=DAY#<day>         counts of one UTC day (rollup)
//
// The META items alone are in the sparse index gsi1 (gsi1pk=ACCOUNTS,
// gsi1sk=<account_id>), which lists the accounts: a silent account writes
// nothing, so it can only be found from what it wrote before.
const (
	prefixEvent   = "EVT#"
	prefixAccount = "ACCT#"
	prefixMinute  = "MIN#"
	prefixDay     = "DAY#"
	skEvent       = "EVT"
	skMeta        = "META"
	gsiAccounts   = "ACCOUNTS" // the one partition of the account index

	// maxQueueTime is how long a message can wait in the telemetry queue: the
	// default SQS retention, 4 days.
	maxQueueTime = 4 * 24 * time.Hour
	// dedupeTTL must outlive the window in which an event is accepted
	// (telemetry.MaxAge, 7 days) plus the time its copy can wait in the queue,
	// or a resent event would be counted again. One day is margin.
	dedupeTTL = telemetry.MaxAge + maxQueueTime + 24*time.Hour
	minuteTTL = 48 * time.Hour
	// dayTTL is counted from the start of the day. It keeps a full "last week"
	// readable (the day itself, 7 more) with one day of margin.
	dayTTL = 9 * 24 * time.Hour

	// lastSeenLayout has a fixed width, so that the string order used by the
	// condition is the time order (RFC3339Nano trims trailing zeros).
	lastSeenLayout = "2006-01-02T15:04:05.000000000Z"

	conditionFailed     = "ConditionalCheckFailed"
	transactionConflict = "TransactionConflict"

	// Events of one busy account write the same minute and META items, so
	// concurrent workers can conflict. A conflict is retried here a few times
	// before the message is handed back to SQS, so valid events do not end up
	// in the dead-letter queue under load.
	conflictAttempts = 4
	conflictBackoff  = 20 * time.Millisecond
)

// MetricsAPI is the subset of *dynamodb.Client used by Metrics.
type MetricsAPI interface {
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// Metrics stores account metrics in the single table.
type Metrics struct {
	client MetricsAPI
	table  string
	now    func() time.Time
}

var _ metrics.Recorder = (*Metrics)(nil)

// NewMetrics returns the metrics store of table.
func NewMetrics(client MetricsAPI, table string) *Metrics {
	return &Metrics{client: client, table: table, now: time.Now}
}

// Record implements metrics.Recorder. The dedupe marker and the counters are
// written in one transaction, so an event is counted exactly once. last_seen_at
// is written afterwards; it is a maximum, so it is safe to apply it again for a
// duplicate, which repairs a delivery that failed between the two writes.
func (m *Metrics) Record(ctx context.Context, e telemetry.Event) (bool, error) {
	at, err := e.Time()
	if err != nil {
		return false, fmt.Errorf("event time: %w", err)
	}
	at = at.UTC()

	duplicate, err := m.write(ctx, m.transaction(e, at))
	if err != nil {
		return false, err
	}

	if err := m.touch(ctx, e.AccountID, at); err != nil {
		return false, err
	}
	return duplicate, nil
}

// write runs the transaction. It reports a duplicate when the dedupe marker
// already exists.
func (m *Metrics) write(ctx context.Context, items []types.TransactWriteItem) (bool, error) {
	err := transact(ctx, m.client, items)
	switch {
	case err == nil:
		return false, nil
	case firstConditionFailed(err):
		return true, nil
	}
	return false, fmt.Errorf("dynamodb record event: %w", err)
}

type transactor interface {
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// transact runs a transaction, retrying conflicts with jittered backoff. A
// failed condition of the first item is returned at once, not retried.
func transact(ctx context.Context, client transactor, items []types.TransactWriteItem) error {
	for attempt := 1; ; attempt++ {
		_, err := client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
		if err == nil || firstConditionFailed(err) || !isConflict(err) || attempt == conflictAttempts {
			return err
		}
		step := conflictBackoff << (attempt - 1)
		wait := step/2 + rand.N(step/2+1) //nolint:gosec // jitter, not a secret
		select {
		case <-ctx.Done():
			return fmt.Errorf("retry interrupted: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// transaction builds the writes of one event. The marker must stay first: its
// cancellation reason is what tells a duplicate.
func (m *Metrics) transaction(e telemetry.Event, at time.Time) []types.TransactWriteItem {
	failed := 0
	if e.Status == telemetry.StatusError {
		failed = 1
	}
	minute := at.Truncate(time.Minute)
	day := at.Truncate(24 * time.Hour) // UTC midnight: at is UTC

	add := "ADD #total :one, #errors :failed"
	if e.LatencyMS != nil {
		add += ", #bucket :one"
	}
	names := map[string]string{
		"#total": "total", "#errors": "errors", "#account": "account_id", "#minute": "minute", "#ttl": AttrTTL,
	}
	if e.LatencyMS != nil {
		names["#bucket"] = latencyAttr(metrics.BucketIndex(*e.LatencyMS))
	}

	return []types.TransactWriteItem{
		{Put: &types.Put{
			TableName: aws.String(m.table),
			Item: map[string]types.AttributeValue{
				AttrPK:        str(prefixEvent + e.EventID),
				AttrSK:        str(skEvent),
				"account_id":  str(e.AccountID),
				"occurred_at": str(e.OccurredAt),
				AttrTTL:       num(m.now().Add(dedupeTTL).Unix()),
			},
			ConditionExpression: aws.String("attribute_not_exists(" + AttrPK + ")"),
		}},
		{Update: &types.Update{
			TableName:                aws.String(m.table),
			Key:                      key(prefixAccount+e.AccountID, prefixMinute+metrics.MinuteKey(at)),
			UpdateExpression:         aws.String(add + " SET #ttl = if_not_exists(#ttl, :ttl), #account = :account, #minute = :minute"),
			ExpressionAttributeNames: names,
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":one":     num(1),
				":failed":  num(int64(failed)),
				":ttl":     num(minute.Add(minuteTTL).Unix()),
				":account": str(e.AccountID),
				":minute":  str(metrics.MinuteKey(at)),
			},
		}},
		{Update: &types.Update{
			TableName: aws.String(m.table),
			Key:       key(prefixAccount+e.AccountID, skMeta),
			// The summary expires a while after the account's last event.
			// The index is KEYS_ONLY and its keys never change once set, so
			// later updates of this item do not write to it: the index costs one
			// write per account, not one per event.
			UpdateExpression: aws.String("ADD events_total :one SET account_id = :account, #ttl = :ttl, " +
				AttrGSI1PK + " = if_not_exists(" + AttrGSI1PK + ", :accounts), " +
				AttrGSI1SK + " = if_not_exists(" + AttrGSI1SK + ", :account)"),
			ExpressionAttributeNames: map[string]string{"#ttl": AttrTTL},
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":one": num(1), ":account": str(e.AccountID), ":ttl": num(m.now().Add(dedupeTTL).Unix()),
				":accounts": str(gsiAccounts),
			},
		}},
		{Update: &types.Update{
			TableName:        aws.String(m.table),
			Key:              key(prefixAccount+e.AccountID, prefixDay+metrics.DayKey(at)),
			UpdateExpression: aws.String("ADD #total :one, #errors :failed SET #account = :account, #day = :day, #ttl = if_not_exists(#ttl, :ttl)"),
			ExpressionAttributeNames: map[string]string{
				"#total": "total", "#errors": "errors", "#account": "account_id", "#day": "day", "#ttl": AttrTTL,
			},
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":one":     num(1),
				":failed":  num(int64(failed)),
				":account": str(e.AccountID),
				":day":     str(metrics.DayKey(at)),
				":ttl":     num(day.Add(dayTTL).Unix()),
			},
		}},
	}
}

// touch moves the account's last_seen_at forward to at, never backwards.
func (m *Metrics) touch(ctx context.Context, accountID string, at time.Time) error {
	_, err := m.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           aws.String(m.table),
		Key:                 key(prefixAccount+accountID, skMeta),
		UpdateExpression:    aws.String("SET last_seen_at = :t"),
		ConditionExpression: aws.String("attribute_not_exists(last_seen_at) OR last_seen_at < :t"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":t": str(at.Format(lastSeenLayout)),
		},
	})
	var older *types.ConditionalCheckFailedException
	if err != nil && !errors.As(err, &older) {
		return fmt.Errorf("dynamodb update last seen: %w", err)
	}
	return nil
}

// firstConditionFailed reports whether the transaction was cancelled by the
// condition of its first item, the only one that has a condition here.
func firstConditionFailed(err error) bool {
	var canceled *types.TransactionCanceledException
	return errors.As(err, &canceled) && len(canceled.CancellationReasons) > 0 &&
		aws.ToString(canceled.CancellationReasons[0].Code) == conditionFailed
}

// isConflict reports whether the transaction lost a race with another write to
// the same items.
func isConflict(err error) bool {
	var canceled *types.TransactionCanceledException
	if !errors.As(err, &canceled) {
		return false
	}
	for _, r := range canceled.CancellationReasons {
		if aws.ToString(r.Code) == transactionConflict {
			return true
		}
	}
	return false
}

// Account returns the summary of an account and its minutes, oldest first. An
// unknown account gives a zero summary and no minutes.
func (m *Metrics) Account(ctx context.Context, accountID string) (metrics.Account, []metrics.Minute, error) {
	account := metrics.Account{AccountID: accountID}
	var minutes []metrics.Minute
	pages := dynamodb.NewQueryPaginator(m.client, &dynamodb.QueryInput{
		TableName:                 aws.String(m.table),
		KeyConditionExpression:    aws.String(AttrPK + " = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(prefixAccount + accountID)},
		ConsistentRead:            aws.Bool(true),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return account, nil, fmt.Errorf("dynamodb query account: %w", err)
		}
		for _, item := range page.Items {
			sk := stringAttr(item, AttrSK)
			switch {
			case sk == skMeta:
				if account, err = summaryOf(accountID, item); err != nil {
					return account, nil, err
				}
			case strings.HasPrefix(sk, prefixMinute):
				minutes = append(minutes, minuteOf(accountID, item))
			}
		}
	}
	return account, minutes, nil
}

// summaryOf reads a META item; a missing item gives a zero summary.
func summaryOf(accountID string, item map[string]types.AttributeValue) (metrics.Account, error) {
	account := metrics.Account{AccountID: accountID, EventsTotal: intAttr(item, "events_total")}
	if v := stringAttr(item, "last_seen_at"); v != "" {
		at, err := time.Parse(lastSeenLayout, v)
		if err != nil {
			return account, fmt.Errorf("last_seen_at: %w", err)
		}
		account.LastSeenAt = at
	}
	return account, nil
}

// minuteOf reads a minute item.
func minuteOf(accountID string, item map[string]types.AttributeValue) metrics.Minute {
	bucket := metrics.Minute{
		AccountID: accountID,
		Minute:    strings.TrimPrefix(stringAttr(item, AttrSK), prefixMinute),
		Total:     intAttr(item, "total"),
		Errors:    intAttr(item, "errors"),
		Latency:   make([]int, len(metrics.LatencyBoundsMS)),
	}
	for i := range bucket.Latency {
		bucket.Latency[i] = intAttr(item, latencyAttr(i))
	}
	return bucket
}

// latencyAttr is the attribute that counts histogram bucket i: h00, h01, ...
func latencyAttr(i int) string { return fmt.Sprintf("h%02d", i) }

func key(pk, sk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{AttrPK: str(pk), AttrSK: str(sk)}
}

func str(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }

func num(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}

func stringAttr(item map[string]types.AttributeValue, name string) string {
	if v, ok := item[name].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

// intAttr returns 0 for a missing attribute: counters only exist once used.
func intAttr(item map[string]types.AttributeValue, name string) int {
	v, ok := item[name].(*types.AttributeValueMemberN)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(v.Value)
	if err != nil {
		return 0
	}
	return n
}
