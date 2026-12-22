// Package bus announces events of this service. An event is written to an outbox
// in the same transaction as the change it describes, published afterwards and
// removed only after the bus accepted it. Delivery is therefore at least once:
// consumers dedupe on the event_id of the detail.
package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Source is the EventBridge source of every event this service publishes.
const Source = "cx.incident-service"

const (
	// TTL is how long an event waits in the outbox before it is given up.
	TTL = 24 * time.Hour

	// batch is the most events one flush reads.
	batch = 100
	// publishTimeout bounds one publish call.
	publishTimeout = 3 * time.Second
	// maxFailures ends a flush early: the bus is probably down.
	maxFailures = 3
)

// Event is one outbox item.
type Event struct {
	ID         string // the event_id of Detail, the same on every attempt
	DetailType string
	Detail     []byte    // the JSON detail object
	At         time.Time // when what it describes happened; orders the outbox
}

// Publisher puts one event on the bus.
type Publisher interface {
	Publish(ctx context.Context, detailType string, detail []byte) error
}

// Outbox holds the events that the bus has not accepted yet.
type Outbox interface {
	// Pending returns at most limit events, oldest first.
	Pending(ctx context.Context, limit int) ([]Event, error)
	// Delete removes an event. Removing one that is gone is not an error.
	Delete(ctx context.Context, e Event) error
}

// Relay moves events from the outbox to the bus.
type Relay struct {
	Outbox    Outbox
	Publisher Publisher
	Logger    *slog.Logger
}

// Flush publishes the pending events, those left by earlier runs included, and
// deletes each one the bus accepted. A failure leaves the event pending and the
// flush goes on, up to maxFailures. Flushes that overlap may both send an event.
func (r *Relay) Flush(ctx context.Context) error {
	events, err := r.Outbox.Pending(ctx, batch)
	if err != nil {
		return fmt.Errorf("listing outbox: %w", err)
	}
	var errs []error
	published, failed := 0, 0
	for _, e := range events {
		if failed >= maxFailures {
			break
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("flush stopped: %w", err))
			break
		}
		pctx, cancel := context.WithTimeout(ctx, publishTimeout)
		err := r.Publisher.Publish(pctx, e.DetailType, e.Detail)
		cancel()
		if err != nil {
			err = fmt.Errorf("publishing %s: %w", e.ID, err)
		} else {
			published++
			r.Logger.InfoContext(ctx, "event published", "event_id", e.ID, "incident_id", incidentID(e.Detail))
			// If this fails the event is sent again, with the same event_id.
			if err = r.Outbox.Delete(ctx, e); err != nil {
				err = fmt.Errorf("removing published %s from outbox: %w", e.ID, err)
			}
		}
		if err != nil {
			failed++
			errs = append(errs, err)
			r.Logger.ErrorContext(ctx, "event left in outbox", "event_id", e.ID, "error", err.Error())
		}
	}
	if len(events) > 0 {
		r.Logger.InfoContext(ctx, "outbox flushed", "pending", len(events), "published", published, "failed", failed)
	}
	return errors.Join(errs...)
}

// incidentID is only for the logs: a detail without one gives "".
func incidentID(detail []byte) string {
	var d struct {
		IncidentID string `json:"incident_id"`
	}
	_ = json.Unmarshal(detail, &d)
	return d.IncidentID
}
