// Package queue puts accepted telemetry events on the queue the metrics worker
// consumes.
package queue

import (
	"context"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Publisher queues events. An error means that some events may not have been
// queued (others may have), so the caller has to send all of them again;
// consumers dedupe on event_id.
type Publisher interface {
	Publish(ctx context.Context, events []telemetry.Event) error
}
