package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	batchSize    = 10 // SendMessageBatch limit
	sendAttempts = 3  // first try plus two retries of the failed entries
	baseBackoff  = 100 * time.Millisecond

	// attrAccountID is the message attribute that carries the account.
	attrAccountID = "account_id"
)

// API is the subset of *sqs.Client used by SQS.
type API interface {
	GetQueueUrl(ctx context.Context, in *sqs.GetQueueUrlInput, opts ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error)
	SendMessageBatch(ctx context.Context, in *sqs.SendMessageBatchInput, opts ...func(*sqs.Options)) (*sqs.SendMessageBatchOutput, error)
}

// SQS is a Publisher that sends one message per event.
type SQS struct {
	client  API
	name    string
	backoff time.Duration

	mu  sync.Mutex // guards url
	url string
}

var _ Publisher = (*SQS)(nil)

// NewSQS returns a publisher for the queue at url. When url is empty it is
// looked up from name on first use.
func NewSQS(client API, name, url string) *SQS {
	return &SQS{client: client, name: name, url: url, backoff: baseBackoff}
}

// Publish implements Publisher. It stops at the first chunk that cannot be sent.
func (q *SQS) Publish(ctx context.Context, events []telemetry.Event) error {
	if len(events) == 0 {
		return nil
	}
	url, err := q.queueURL(ctx)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(events, batchSize) {
		entries := make([]types.SendMessageBatchRequestEntry, len(chunk))
		for i, e := range chunk {
			body, err := messageBody(e)
			if err != nil {
				return fmt.Errorf("encoding event: %w", err)
			}
			entries[i] = types.SendMessageBatchRequestEntry{
				Id:          aws.String(strconv.Itoa(i)), // unique within the request only
				MessageBody: aws.String(body),
				MessageAttributes: map[string]types.MessageAttributeValue{
					attrAccountID: {DataType: aws.String("String"), StringValue: aws.String(e.AccountID)},
				},
			}
		}
		if err := q.send(ctx, url, entries); err != nil {
			return err
		}
	}
	return nil
}

// send sends one chunk, retrying the entries SQS reports as failed. Errors of
// the request itself are already retried by the SDK.
func (q *SQS) send(ctx context.Context, url string, entries []types.SendMessageBatchRequestEntry) error {
	for attempt := 1; ; attempt++ {
		out, err := q.client.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{QueueUrl: aws.String(url), Entries: entries})
		if err != nil {
			return fmt.Errorf("sqs send message batch: %w", err)
		}
		if len(out.Failed) == 0 {
			return nil
		}

		failed := make(map[string]bool, len(out.Failed))
		senderFault := false
		for _, f := range out.Failed {
			failed[aws.ToString(f.Id)] = true
			senderFault = senderFault || f.SenderFault
		}
		// A message SQS rejects as our fault fails again however often it is sent.
		if senderFault || attempt == sendAttempts {
			return fmt.Errorf("sqs send message batch: %d entries failed after %d attempts: %s: %s",
				len(out.Failed), attempt, aws.ToString(out.Failed[0].Code), aws.ToString(out.Failed[0].Message))
		}
		entries = slices.DeleteFunc(slices.Clone(entries), func(e types.SendMessageBatchRequestEntry) bool {
			return !failed[aws.ToString(e.Id)]
		})

		// Exponential backoff with jitter: between half and all of the step.
		step := q.backoff << (attempt - 1)
		wait := step/2 + rand.N(step/2+1) //nolint:gosec // jitter, not a secret
		select {
		case <-ctx.Done():
			return fmt.Errorf("sqs send message batch: retry interrupted: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// queueURL returns the cached URL or looks it up. The lock is not held during
// the call, so that each caller waits no longer than its own context allows;
// concurrent first calls may look it up more than once, which is harmless.
func (q *SQS) queueURL(ctx context.Context) (string, error) {
	q.mu.Lock()
	url := q.url
	q.mu.Unlock()
	if url != "" {
		return url, nil
	}

	out, err := q.client.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(q.name)})
	if err != nil {
		return "", fmt.Errorf("sqs get queue url: %w", err)
	}
	if url = aws.ToString(out.QueueUrl); url == "" {
		return "", errors.New("sqs get queue url: empty url")
	}
	q.mu.Lock()
	q.url = url
	q.mu.Unlock()
	return url, nil
}

// messageBody is the event as JSON. SQS refuses U+FFFE and U+FFFF, which
// encoding/json leaves unescaped, so they are escaped here (they can only be
// inside a string).
func messageBody(e telemetry.Event) (string, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	b = bytes.ReplaceAll(b, []byte("\uFFFE"), []byte(`\ufffe`))
	b = bytes.ReplaceAll(b, []byte("\uFFFF"), []byte(`\uffff`))
	return string(b), nil
}
