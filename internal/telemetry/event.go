// Package telemetry is the model of the account telemetry events the service
// accepts, with their validation. The rules mirror
// contracts/events/telemetry.event.json.
package telemetry

import "time"

// Event types.
const (
	TypeAPICall = "api_call"
	TypeLogin   = "login"
)

// Event statuses.
const (
	StatusOK    = "ok"
	StatusError = "error"
)

// Limits of an event and of a batch.
const (
	MaxEventIDLen   = 100
	MaxAccountIDLen = 64
	MaxEndpointLen  = 200
	MaxLatencyMS    = 600_000
	MaxBatchSize    = 100

	// MaxFutureSkew is how far ahead of now occurred_at may be (clock drift).
	MaxFutureSkew = 5 * time.Minute
	// MaxAge is how old occurred_at may be (late delivery).
	MaxAge = 7 * 24 * time.Hour
)

// Event is one telemetry event.
type Event struct {
	EventID   string `json:"event_id"` // dedupe key
	AccountID string `json:"account_id"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	// LatencyMS is a pointer because 0 is valid and absence is not the same.
	LatencyMS *int `json:"latency_ms,omitempty"`
	// OccurredAt stays a string so that a bad value is reported as a field
	// error; use Time after Validate.
	OccurredAt string `json:"occurred_at"`
	Endpoint   string `json:"endpoint,omitempty"`
}

// Batch is a group of events sent in one request.
type Batch struct {
	Events []Event `json:"events"`
}
