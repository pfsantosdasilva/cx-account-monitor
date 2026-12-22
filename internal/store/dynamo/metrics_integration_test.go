//go:build integration

package dynamo_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Requires `docker compose up -d --wait`.
func newStore(t *testing.T) (context.Context, *dynamo.Metrics) {
	t.Helper()
	ctx, client, table := newTable(t)
	return ctx, dynamo.NewMetrics(client, table)
}

func newIncidentStore(t *testing.T) (context.Context, *dynamo.Incidents) {
	t.Helper()
	ctx, client, table := newTable(t)
	return ctx, dynamo.NewIncidents(client, table)
}

// newTable creates a table that lasts as long as the test.
func newTable(t *testing.T) (context.Context, *dynamodb.Client, string) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	clients, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", DynamoDBEndpoint: "http://localhost:8000"})
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("metrics-test-%d", time.Now().UnixNano())
	if err := dynamo.EnsureTable(ctx, clients.DynamoDB, table); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = clients.DynamoDB.DeleteTable(context.Background(), &dynamodb.DeleteTableInput{TableName: aws.String(table)})
	})
	return ctx, clients.DynamoDB, table
}

// recent is a whole minute shortly before now. Fixed past dates would not do:
// their minute buckets are already expired, and DynamoDB Local deletes them.
func recent() time.Time { return time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute) }

func event(id, status string, at time.Time, latency int) telemetry.Event {
	return telemetry.Event{
		EventID: id, AccountID: "acct-test", Type: telemetry.TypeAPICall, Status: status,
		LatencyMS: &latency, OccurredAt: at.Format(time.RFC3339Nano),
	}
}

func record(ctx context.Context, t *testing.T, store *dynamo.Metrics, e telemetry.Event, wantDuplicate bool) {
	t.Helper()
	duplicate, err := store.Record(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate != wantDuplicate {
		t.Fatalf("%s: duplicate = %v, want %v", e.EventID, duplicate, wantDuplicate)
	}
}

func read(ctx context.Context, t *testing.T, store *dynamo.Metrics) (metrics.Account, []metrics.Minute) {
	t.Helper()
	account, minutes, err := store.Account(ctx, "acct-test")
	if err != nil {
		t.Fatal(err)
	}
	return account, minutes
}

func TestRecordCountsAnEventOnce(t *testing.T) {
	ctx, store := newStore(t)
	e := event("tel-test-1", telemetry.StatusOK, recent(), 120)
	record(ctx, t, store, e, false)
	record(ctx, t, store, e, true)

	account, minutes := read(ctx, t, store)
	if account.EventsTotal != 1 || len(minutes) != 1 || minutes[0].Total != 1 || minutes[0].Errors != 0 {
		t.Fatalf("account %+v, minutes %+v", account, minutes)
	}
}

func TestRecordOutOfOrder(t *testing.T) {
	ctx, store := newStore(t)
	minute := recent()
	newest := minute.Add(500 * time.Millisecond)
	older := minute.Add(-time.Minute)
	record(ctx, t, store, event("tel-test-new", telemetry.StatusError, newest, 2300), false)
	record(ctx, t, store, event("tel-test-old", telemetry.StatusOK, older, 0), false)
	// Same second as the newest but without a fraction: still older.
	record(ctx, t, store, event("tel-test-mid", telemetry.StatusOK, newest.Truncate(time.Second), 100_000), false)

	account, minutes := read(ctx, t, store)
	if account.EventsTotal != 3 || !account.LastSeenAt.Equal(newest) {
		t.Fatalf("account = %+v, want 3 events last seen %s", account, newest)
	}
	if len(minutes) != 2 || minutes[0].Minute != metrics.MinuteKey(older) || minutes[1].Minute != metrics.MinuteKey(minute) {
		t.Fatalf("minutes = %+v", minutes)
	}
	first, second := minutes[0], minutes[1]
	if first.Total != 1 || first.Errors != 0 || first.Latency[0] != 1 {
		t.Errorf("older minute = %+v", first)
	}
	// 2300 ms is in h09, 100000 ms in h11.
	if second.Total != 2 || second.Errors != 1 || second.Latency[9] != 1 || second.Latency[11] != 1 {
		t.Errorf("newer minute = %+v", second)
	}
}

func TestRecordWithoutLatency(t *testing.T) {
	ctx, store := newStore(t)
	e := event("tel-test-login", telemetry.StatusError, recent(), 0)
	e.Type, e.LatencyMS = telemetry.TypeLogin, nil
	record(ctx, t, store, e, false)

	_, minutes := read(ctx, t, store)
	if len(minutes) != 1 || minutes[0].Errors != 1 {
		t.Fatalf("minutes = %+v", minutes)
	}
	for i, n := range minutes[0].Latency {
		if n != 0 {
			t.Fatalf("bucket %d = %d, want no latency counted", i, n)
		}
	}
}
