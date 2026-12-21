//go:build integration

package queue_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/queue"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Requires `docker compose up -d --wait`.
func TestPublishAgainstElasticMQ(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", SQSEndpoint: "http://localhost:9324"})
	if err != nil {
		t.Fatal(err)
	}
	// A queue of its own, so that nothing else reads or fills it.
	name := fmt.Sprintf("publish-test-%d", time.Now().UnixNano())
	created, err := clients.SQS.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = clients.SQS.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: created.QueueUrl})
	})

	latency := 0
	want := map[string]telemetry.Event{}
	var events []telemetry.Event
	for i := range 25 {
		e := telemetry.Event{
			EventID: fmt.Sprintf("tel-test-%d", i), AccountID: fmt.Sprintf("acct-test-%d", i%3),
			Type: telemetry.TypeAPICall, Status: telemetry.StatusOK, LatencyMS: &latency,
			OccurredAt: time.Now().UTC().Format(time.RFC3339), Endpoint: "/v1/orders",
		}
		events = append(events, e)
		want[e.EventID] = e
	}
	if err := queue.NewSQS(clients.SQS, name, "").Publish(ctx, events); err != nil {
		t.Fatal(err)
	}

	for len(want) > 0 {
		out, err := clients.SQS.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: created.QueueUrl, MaxNumberOfMessages: 10, WaitTimeSeconds: 2,
			MessageAttributeNames: []string{"All"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Messages) == 0 {
			t.Fatalf("%d events never arrived", len(want))
		}
		for _, m := range out.Messages {
			var got telemetry.Event
			if err := json.Unmarshal([]byte(aws.ToString(m.Body)), &got); err != nil {
				t.Fatal(err)
			}
			sent, ok := want[got.EventID]
			if !ok {
				t.Fatalf("unexpected or repeated event %q", got.EventID)
			}
			delete(want, got.EventID)
			if got.AccountID != sent.AccountID || got.OccurredAt != sent.OccurredAt || got.LatencyMS == nil {
				t.Fatalf("got %+v, want %+v", got, sent)
			}
			if attr := aws.ToString(m.MessageAttributes["account_id"].StringValue); attr != sent.AccountID {
				t.Fatalf("account_id attribute = %q, want %q", attr, sent.AccountID)
			}
		}
	}
}
