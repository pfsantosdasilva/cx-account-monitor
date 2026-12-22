// Package metrics is the model of the per-account metrics built from telemetry.
package metrics

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// LatencyBoundsMS are the inclusive upper bounds of the latency histogram in
// milliseconds; the last one stands for +Inf. Stored counts refer to a bound by
// its position, so changing the list changes the meaning of stored buckets.
var LatencyBoundsMS = []int{25, 50, 100, 200, 300, 500, 750, 1000, 2000, 5000, 10000, math.MaxInt}

// BucketIndex returns the position in LatencyBoundsMS of the bucket that counts
// a latency of ms.
func BucketIndex(ms int) int {
	i, _ := slices.BinarySearch(LatencyBoundsMS, ms)
	return i
}

// MinuteLayout is the format of a minute key.
const MinuteLayout = "2006-01-02T15:04"

// MinuteKey is the UTC minute that t belongs to. It is derived from the time of
// the event, not of its arrival, so late and out-of-order events are counted in
// the right minute.
func MinuteKey(t time.Time) string {
	return t.UTC().Truncate(time.Minute).Format(MinuteLayout)
}

// DayLayout is the format of a day key.
const DayLayout = "2006-01-02"

// DayKey is the UTC day that t belongs to.
func DayKey(t time.Time) string { return t.UTC().Format(DayLayout) }

// Recorder adds events to the metrics of their account.
type Recorder interface {
	// Record counts a valid event once. duplicate is true when its event_id was
	// already counted. An error is transient: the event must be recorded again.
	Record(ctx context.Context, e telemetry.Event) (duplicate bool, err error)
}

// Account is the all-time summary of one account.
type Account struct {
	AccountID   string    `json:"account_id"`
	EventsTotal int       `json:"events_total"`
	LastSeenAt  time.Time `json:"last_seen_at"`
}

// Minute is what one account did in one minute.
type Minute struct {
	AccountID string `json:"account_id"`
	Minute    string `json:"minute"` // MinuteLayout, UTC
	Total     int    `json:"total"`
	Errors    int    `json:"errors"`
	// Latency counts events per bucket, in the order of LatencyBoundsMS.
	Latency []int `json:"latency"`
}
