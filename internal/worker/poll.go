package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

const (
	waitSeconds  = 10 // long poll
	maxMessages  = 10 // ReceiveMessage limit
	sqsTimeout   = (waitSeconds + 5) * time.Second
	errorBackoff = 2 * time.Second
)

// SQSAPI is the subset of *sqs.Client used by Poller.
type SQSAPI interface {
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// Poller feeds a Handler from a queue, for local runs, where there is no Lambda
// event source mapping.
type Poller struct {
	Client   SQSAPI
	QueueURL string
	Handler  *Handler
	Logger   *slog.Logger
}

// Run polls until ctx is cancelled. A batch already received is finished first.
func (p *Poller) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := p.PollOnce(ctx); err != nil && ctx.Err() == nil {
			p.Logger.ErrorContext(ctx, "poll failed", "error", err.Error())
			select {
			case <-ctx.Done():
			case <-time.After(errorBackoff):
			}
		}
	}
}

// PollOnce receives one batch, handles it and deletes the messages that are not
// reported as failed, like the Lambda integration does. Failed messages become
// visible again and move to the dead-letter queue after too many receives.
func (p *Poller) PollOnce(ctx context.Context) error {
	receiveCtx, cancel := context.WithTimeout(ctx, sqsTimeout)
	defer cancel()
	out, err := p.Client.ReceiveMessage(receiveCtx, &sqs.ReceiveMessageInput{
		QueueUrl:            aws.String(p.QueueURL),
		MaxNumberOfMessages: maxMessages,
		WaitTimeSeconds:     waitSeconds,
		// Lambda always passes it; a direct receive has to ask.
		MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameSentTimestamp},
	})
	if err != nil {
		return fmt.Errorf("sqs receive message: %w", err)
	}
	if len(out.Messages) == 0 {
		return nil
	}

	batch := events.SQSEvent{Records: make([]events.SQSMessage, len(out.Messages))}
	for i, m := range out.Messages {
		batch.Records[i] = events.SQSMessage{
			MessageId:     aws.ToString(m.MessageId),
			ReceiptHandle: aws.ToString(m.ReceiptHandle),
			Body:          aws.ToString(m.Body),
			Attributes:    m.Attributes,
		}
	}
	// Shutdown must not interrupt a batch half way; every call has its own timeout.
	ctx = context.WithoutCancel(ctx)
	resp, err := p.Handler.Handle(ctx, batch)
	if err != nil {
		return err
	}
	failed := make(map[string]bool, len(resp.BatchItemFailures))
	for _, f := range resp.BatchItemFailures {
		failed[f.ItemIdentifier] = true
	}
	for _, m := range batch.Records {
		if failed[m.MessageId] {
			continue
		}
		deleteCtx, cancelDelete := context.WithTimeout(ctx, sqsTimeout)
		_, err := p.Client.DeleteMessage(deleteCtx, &sqs.DeleteMessageInput{
			QueueUrl: aws.String(p.QueueURL), ReceiptHandle: aws.String(m.ReceiptHandle),
		})
		cancelDelete()
		if err != nil {
			// It is delivered again and counted as a duplicate.
			p.Logger.WarnContext(ctx, "delete message failed", "message_id", m.MessageId, "error", err.Error())
		}
	}
	return nil
}
