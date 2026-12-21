package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

var testNow = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// fakeRecorder dedupes by id and fails or blocks for chosen ids.
type fakeRecorder struct {
	seen     map[string]bool
	fail     map[string]error
	recorded []string
}

func (f *fakeRecorder) Record(ctx context.Context, e telemetry.Event) (bool, error) {
	if _, ok := ctx.Deadline(); !ok {
		return false, errors.New("record called without a timeout")
	}
	if err := f.fail[e.EventID]; err != nil {
		return false, err
	}
	if f.seen[e.EventID] {
		return true, nil
	}
	f.seen[e.EventID] = true
	f.recorded = append(f.recorded, e.EventID)
	return false, nil
}

func newHandler(fail map[string]error) (*Handler, *fakeRecorder) {
	rec := &fakeRecorder{seen: map[string]bool{}, fail: fail}
	return &Handler{Recorder: rec, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return testNow }}, rec
}

func body(t *testing.T, id string, at time.Time) string {
	t.Helper()
	b, err := json.Marshal(telemetry.Event{
		EventID: id, AccountID: "acct-test", Type: telemetry.TypeLogin, Status: telemetry.StatusOK,
		OccurredAt: at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHandleMixedBatch(t *testing.T) {
	h, rec := newHandler(map[string]error{"down": errors.New("table unavailable"), "slow": context.DeadlineExceeded})
	bodies := []string{
		body(t, "first", testNow),
		body(t, "down", testNow),
		body(t, "first", testNow),                       // duplicate
		"not json",                                      // dropped
		`{"event_id":"x"}`,                              // dropped: missing fields
		`{"events":[]}`,                                 // dropped: no event
		body(t, "old", testNow.Add(-8*24*time.Hour)),    // dropped: outside the window
		body(t, "queued", testNow.Add(-4*24*time.Hour)), // long in the queue: kept
		body(t, "slow", testNow),
		body(t, "last", testNow),
	}
	var ev events.SQSEvent
	for i, b := range bodies {
		ev.Records = append(ev.Records, events.SQSMessage{MessageId: string(rune('a' + i)), Body: b})
	}

	resp, err := h.Handle(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, f := range resp.BatchItemFailures {
		failed = append(failed, f.ItemIdentifier)
	}
	if want := []string{"b", "i"}; !slices.Equal(failed, want) {
		t.Errorf("failed = %v, want %v", failed, want)
	}
	if want := []string{"first", "queued", "last"}; !slices.Equal(rec.recorded, want) {
		t.Errorf("recorded = %v, want %v", rec.recorded, want)
	}
}
