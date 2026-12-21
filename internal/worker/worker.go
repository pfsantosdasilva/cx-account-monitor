// Package worker consumes telemetry events from the queue and records them.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// recordTimeout bounds the writes of one event.
const recordTimeout = 5 * time.Second

// Handler processes SQS batches of telemetry events, one event per message.
type Handler struct {
	Recorder metrics.Recorder
	Logger   *slog.Logger     // defaults to slog.Default()
	Now      func() time.Time // defaults to time.Now
}

// Handle records the events of a batch in order. Only the messages that failed
// for a transient reason are reported, to be delivered again. A message that
// can never succeed is dropped: retrying it would only fill the dead-letter
// queue.
func (h *Handler) Handle(ctx context.Context, ev events.SQSEvent) (events.SQSEventResponse, error) {
	logger := h.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}

	failures := []events.SQSBatchItemFailure{}
	var recorded, duplicates, dropped int
	for _, m := range ev.Records {
		e, err := parse(m.Body, now())
		if err != nil {
			dropped++
			logger.WarnContext(ctx, "dropping invalid message", "message_id", m.MessageId, "error", err.Error())
			continue
		}
		recordCtx, cancel := context.WithTimeout(ctx, recordTimeout)
		duplicate, err := h.Recorder.Record(recordCtx, e)
		cancel()
		switch {
		case err != nil:
			logger.ErrorContext(ctx, "record failed, will be retried",
				"message_id", m.MessageId, "event_id", e.EventID, "error", err.Error())
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: m.MessageId})
		case duplicate:
			duplicates++
		default:
			recorded++
		}
	}
	logger.InfoContext(ctx, "batch processed", "received", len(ev.Records), "recorded", recorded,
		"duplicates", duplicates, "dropped", dropped, "failed", len(failures))
	return events.SQSEventResponse{BatchItemFailures: failures}, nil
}

// parse returns the single valid event of a message body.
func parse(body string, now time.Time) (telemetry.Event, error) {
	decoded, err := telemetry.Decode(strings.NewReader(body))
	if err != nil {
		return telemetry.Event{}, err
	}
	if len(decoded) != 1 {
		return telemetry.Event{}, errors.New("message must hold exactly one event")
	}
	return decoded[0], decoded[0].Validate(now)
}
