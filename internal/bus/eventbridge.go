package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
)

// EventBridgeAPI is the subset of *eventbridge.Client used by EventBridge.
type EventBridgeAPI interface {
	PutEvents(ctx context.Context, in *eventbridge.PutEventsInput, opts ...func(*eventbridge.Options)) (*eventbridge.PutEventsOutput, error)
}

// EventBridge publishes to a named event bus.
type EventBridge struct {
	Client  EventBridgeAPI
	BusName string
}

var _ Publisher = (*EventBridge)(nil)

// Publish implements Publisher. A rejected entry is an error even though the
// call itself succeeds.
func (p *EventBridge) Publish(ctx context.Context, detailType string, detail []byte) error {
	out, err := p.Client.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []types.PutEventsRequestEntry{{
		EventBusName: aws.String(p.BusName),
		Source:       aws.String(Source),
		DetailType:   aws.String(detailType),
		Detail:       aws.String(string(detail)),
	}}})
	if err != nil {
		return fmt.Errorf("eventbridge put events: %w", err)
	}
	if out.FailedEntryCount > 0 {
		reason := "no reason given"
		if len(out.Entries) > 0 && out.Entries[0].ErrorCode != nil {
			reason = aws.ToString(out.Entries[0].ErrorCode) + ": " + aws.ToString(out.Entries[0].ErrorMessage)
		}
		return errors.New("eventbridge put events: entry rejected: " + reason)
	}
	return nil
}
