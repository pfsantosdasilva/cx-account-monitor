package worker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

type fakeSQS struct {
	messages   []types.Message
	receiveErr error
	onReceive  func()
	deleted    []string
}

func (f *fakeSQS) ReceiveMessage(_ context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	if in.WaitTimeSeconds != 10 || in.MaxNumberOfMessages != 10 {
		return nil, errors.New("unexpected receive parameters")
	}
	if !slices.Contains(in.MessageSystemAttributeNames, types.MessageSystemAttributeNameSentTimestamp) {
		return nil, errors.New("SentTimestamp not requested")
	}
	if f.onReceive != nil {
		f.onReceive()
	}
	return &sqs.ReceiveMessageOutput{Messages: f.messages}, f.receiveErr
}

func (f *fakeSQS) DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	return &sqs.DeleteMessageOutput{}, nil
}

func message(id, body string) types.Message {
	return types.Message{MessageId: aws.String(id), ReceiptHandle: aws.String("handle-" + id), Body: aws.String(body)}
}

func TestPollDeletesExactlyTheNonFailedMessages(t *testing.T) {
	h, _ := newHandler(map[string]error{"down": errors.New("table unavailable")})
	// Cancelled while receiving: the batch must still be finished and deleted.
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeSQS{onReceive: cancel, messages: []types.Message{
		message("ok", body(t, "first", testNow)),
		message("failed", body(t, "down", testNow)),
		message("dup", body(t, "first", testNow)),
		message("invalid", "not json"),
	}}
	p := &Poller{Client: client, QueueURL: "queue", Handler: h, Logger: slog.New(slog.DiscardHandler)}

	p.Run(ctx)

	if want := []string{"handle-ok", "handle-dup", "handle-invalid"}; !slices.Equal(client.deleted, want) {
		t.Fatalf("deleted = %v, want %v", client.deleted, want)
	}
}

func TestPollPassesTheQueueingTime(t *testing.T) {
	h, rec := newHandler(nil)
	occurred := testNow.Add(-8 * 24 * time.Hour)
	m := message("old", body(t, "backlog", occurred))
	m.Attributes = map[string]string{"SentTimestamp": strconv.FormatInt(occurred.Add(time.Hour).UnixMilli(), 10)}
	p := &Poller{Client: &fakeSQS{messages: []types.Message{m}}, QueueURL: "queue", Handler: h, Logger: slog.New(slog.DiscardHandler)}
	if err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"backlog"}; !slices.Equal(rec.recorded, want) {
		t.Fatalf("recorded = %v, want %v", rec.recorded, want)
	}
}

func TestPollOnceReturnsReceiveErrors(t *testing.T) {
	h, _ := newHandler(nil)
	client := &fakeSQS{receiveErr: errors.New("queue unavailable")}
	p := &Poller{Client: client, QueueURL: "queue", Handler: h, Logger: slog.New(slog.DiscardHandler)}
	if err := p.PollOnce(context.Background()); err == nil || len(client.deleted) != 0 {
		t.Fatalf("err = %v, deleted = %v", err, client.deleted)
	}
}
