//go:build integration

package dynamo_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/bus"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
)

func pendingEvents(ctx context.Context, t *testing.T, outbox *dynamo.Outbox) []bus.Event {
	t.Helper()
	events, err := outbox.Pending(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestConcurrentOpensStageOneEvent(t *testing.T) {
	ctx, client, table := newTable(t)
	store, outbox := dynamo.NewIncidents(client, table), dynamo.NewOutbox(client, table)
	at := time.Now().UTC().Truncate(time.Second)
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Open(ctx, incident(fmt.Sprintf("INC-test-%d", n), at)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	won := only(ctx, t, store)
	events := pendingEvents(ctx, t, outbox)
	if len(events) != 1 || events[0].ID != won.ID+":incident.detected" {
		t.Fatalf("events %+v, want the one of %s", events, won.ID)
	}
	// A refused open stages nothing.
	write(ctx, t, store.Open, incident("INC-test-late", at.Add(time.Second)), false)
	if got := pendingEvents(ctx, t, outbox); len(got) != 1 {
		t.Fatalf("%d events after a refused open", len(got))
	}
}

func TestFlushToLocalQueue(t *testing.T) {
	ctx, client, table := newTable(t)
	store, outbox := dynamo.NewIncidents(client, table), dynamo.NewOutbox(client, table)
	clients, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", SQSEndpoint: "http://localhost:9324"})
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("bus-test-%d", time.Now().UnixNano())
	created, err := clients.SQS.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = clients.SQS.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: created.QueueUrl})
	})

	at := time.Now().UTC().Truncate(time.Second)
	// Written newest first; one is older than the outbox keeps events.
	for n, age := range []time.Duration{0, time.Minute, 2 * time.Minute, bus.TTL + time.Hour} {
		i := incident(fmt.Sprintf("INC-test-%d", n), at.Add(-age))
		i.RuleID = fmt.Sprintf("rule-%d", n)
		write(ctx, t, store.Open, i, true)
	}
	events := pendingEvents(ctx, t, outbox)
	if len(events) != 3 {
		t.Fatalf("%d pending, want 3", len(events))
	}
	for n, e := range events {
		if want := fmt.Sprintf("INC-test-%d:incident.detected", 2-n); e.ID != want {
			t.Fatalf("event %d is %s, want %s (oldest first)", n, e.ID, want)
		}
	}

	relay := &bus.Relay{
		Outbox:    outbox,
		Publisher: &bus.LocalQueue{Client: clients.SQS, QueueName: name, Region: "us-east-1"},
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := relay.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if left := pendingEvents(ctx, t, outbox); len(left) != 0 {
		t.Fatalf("%d left in the outbox", len(left))
	}
	got := map[string]bool{}
	for len(got) < 3 {
		out, err := clients.SQS.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: created.QueueUrl, MaxNumberOfMessages: 10, WaitTimeSeconds: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Messages) == 0 {
			t.Fatalf("only %v arrived", got)
		}
		for _, m := range out.Messages {
			var e struct {
				Source string `json:"source"`
				Detail struct {
					EventID string `json:"event_id"`
				} `json:"detail"`
			}
			if err := json.Unmarshal([]byte(aws.ToString(m.Body)), &e); err != nil {
				t.Fatal(err)
			}
			if e.Source != bus.Source {
				t.Fatalf("source = %q", e.Source)
			}
			got[e.Detail.EventID] = true
		}
	}
}
