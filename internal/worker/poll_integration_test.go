//go:build integration

package worker

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
)

// Requires `docker compose up -d --wait`. The worker's clock runs two days
// ahead, as if the message had waited that long in the queue.
func TestPollKeepsAnEventThatAgedInTheQueue(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", SQSEndpoint: "http://localhost:9324"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := clients.SQS.CreateQueue(ctx, &sqs.CreateQueueInput{
		QueueName: aws.String(fmt.Sprintf("poll-test-%d", time.Now().UnixNano())),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = clients.SQS.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: created.QueueUrl})
	})
	if _, err := clients.SQS.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl: created.QueueUrl, MessageBody: aws.String(body(t, "aged", time.Now().Add(-6*24*time.Hour))),
	}); err != nil {
		t.Fatal(err)
	}

	h, rec := newHandler(nil)
	h.Now = func() time.Time { return time.Now().Add(2 * 24 * time.Hour) }
	p := &Poller{Client: clients.SQS, QueueURL: aws.ToString(created.QueueUrl), Handler: h, Logger: slog.New(slog.DiscardHandler)}
	if err := p.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"aged"}; !slices.Equal(rec.recorded, want) {
		t.Fatalf("recorded = %v, want %v", rec.recorded, want)
	}
}
