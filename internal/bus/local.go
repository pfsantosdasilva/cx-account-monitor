package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// SQSAPI is the subset of *sqs.Client used by LocalQueue.
type SQSAPI interface {
	GetQueueUrl(ctx context.Context, in *sqs.GetQueueUrlInput, opts ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error)
	SendMessage(ctx context.Context, in *sqs.SendMessageInput, opts ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
}

// LocalQueue stands in for the bus in local runs: it sends to a queue the
// envelope that EventBridge would deliver to a target.
type LocalQueue struct {
	Client    SQSAPI
	QueueName string
	Region    string
}

var _ Publisher = (*LocalQueue)(nil)

// Envelope is an event as an EventBridge target receives it.
type Envelope struct {
	Version    string          `json:"version"`
	ID         string          `json:"id"`
	DetailType string          `json:"detail-type"`
	Source     string          `json:"source"`
	Account    string          `json:"account"`
	Time       string          `json:"time"`
	Region     string          `json:"region"`
	Resources  []string        `json:"resources"`
	Detail     json.RawMessage `json:"detail"`
}

// Publish implements Publisher.
func (p *LocalQueue) Publish(ctx context.Context, detailType string, detail []byte) error {
	body, err := json.Marshal(Envelope{
		Version: "0", ID: rand.Text(), DetailType: detailType, Source: Source,
		Account: "000000000000", Time: time.Now().UTC().Format(time.RFC3339), Region: p.Region,
		Resources: []string{}, Detail: detail,
	})
	if err != nil {
		return fmt.Errorf("encoding envelope: %w", err)
	}
	queue, err := p.Client.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(p.QueueName)})
	if err != nil {
		return fmt.Errorf("sqs get queue url: %w", err)
	}
	if _, err := p.Client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl: queue.QueueUrl, MessageBody: aws.String(string(body)),
	}); err != nil {
		return fmt.Errorf("sqs send message: %w", err)
	}
	return nil
}
