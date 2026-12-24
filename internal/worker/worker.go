// Package worker consumes telemetry events from the queue and records them.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/archive"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	recordTimeout  = 5 * time.Second  // the writes of one event
	archiveTimeout = 10 * time.Second // the one archive write of a batch

	// attrSentTimestamp is the SQS attribute with the queueing time, in Unix ms.
	attrSentTimestamp = "SentTimestamp"
)

// Handler processes SQS batches of telemetry events, one event per message.
type Handler struct {
	Recorder metrics.Recorder
	Archiver archive.Archiver
	Logger   *slog.Logger     // defaults to slog.Default()
	Now      func() time.Time // defaults to time.Now
}

// Handle records the events of a batch in order, then archives them in one
// write. Only the messages that failed for a transient reason are reported, to
// be delivered again. A message that can never succeed is dropped: retrying it
// would only fill the dead-letter queue.
//
// The archive is at-least-once: it gets every valid event, duplicates included.
// If it cannot be written, every valid message is reported as failed; the
// redelivery counts nothing twice and archives them.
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
	var valid []telemetry.Event
	var validIDs []string // message ids of valid
	for _, m := range ev.Records {
		e, err := parse(m.Body, sentAt(m, now()))
		if err != nil {
			dropped++
			logger.WarnContext(ctx, "dropping invalid message", "message_id", m.MessageId, "error", err.Error())
			continue
		}
		valid = append(valid, e)
		validIDs = append(validIDs, m.MessageId)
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
	if len(valid) > 0 {
		archiveCtx, cancel := context.WithTimeout(ctx, archiveTimeout)
		err := h.Archiver.Write(archiveCtx, valid)
		cancel()
		if err != nil {
			logger.ErrorContext(ctx, "archive failed, batch will be retried", "events", len(valid), "error", err.Error())
			failures = failures[:0]
			for _, id := range validIDs {
				failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: id})
			}
		}
	}
	logger.InfoContext(ctx, "batch processed", "received", len(ev.Records), "recorded", recorded,
		"duplicates", duplicates, "dropped", dropped, "failed", len(failures))
	return events.SQSEventResponse{BatchItemFailures: failures}, nil
}

// sentAt returns when the message was queued, or fallback if SQS did not say.
// The time window of an event is checked against it: an event that was valid
// when it was accepted stays valid however long it waits in a backlog.
func sentAt(m events.SQSMessage, fallback time.Time) time.Time {
	ms, err := strconv.ParseInt(m.Attributes[attrSentTimestamp], 10, 64)
	if err != nil || ms <= 0 {
		return fallback
	}
	return time.UnixMilli(ms)
}

// parse returns the single event of a message body, valid at the given time.
func parse(body string, at time.Time) (telemetry.Event, error) {
	decoded, err := telemetry.Decode(strings.NewReader(body))
	if err != nil {
		return telemetry.Event{}, err
	}
	if len(decoded) != 1 {
		return telemetry.Event{}, errors.New("message must hold exactly one event")
	}
	return decoded[0], decoded[0].Validate(at)
}
