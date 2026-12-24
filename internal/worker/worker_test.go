package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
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

// fakeArchiver keeps the ids of each write.
type fakeArchiver struct {
	err    error
	writes [][]string
}

func (f *fakeArchiver) Write(ctx context.Context, events []telemetry.Event) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("archive called without a timeout")
	}
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.EventID
	}
	f.writes = append(f.writes, ids)
	return f.err
}

func newHandler(fail map[string]error) (*Handler, *fakeRecorder) {
	rec := &fakeRecorder{seen: map[string]bool{}, fail: fail}
	return &Handler{Recorder: rec, Archiver: &fakeArchiver{}, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return testNow }}, rec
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

func TestHandleChecksAgeAtQueueingTime(t *testing.T) {
	const day = 24 * time.Hour
	ms := func(at time.Time) string { return strconv.FormatInt(at.UnixMilli(), 10) }
	tests := []struct {
		name     string
		occurred time.Time
		sent     string // SentTimestamp; empty: not set
		want     bool   // recorded
	}{
		{"valid when queued, too old now", testNow.Add(-9 * day), ms(testNow.Add(-3 * day)), true},
		{"already too old when queued", testNow.Add(-9 * day), ms(testNow.Add(-day)), false},
		{"in the future when queued", testNow, ms(testNow.Add(-day)), false},
		{"no timestamp: checked against now", testNow.Add(-8 * day), "", false},
		{"bad timestamp: checked against now", testNow.Add(-8 * day), "soon", false},
		{"bad timestamp, recent event", testNow, "0", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, rec := newHandler(nil)
			m := events.SQSMessage{MessageId: "a", Body: body(t, "event", tt.occurred)}
			if tt.sent != "" {
				m.Attributes = map[string]string{"SentTimestamp": tt.sent}
			}
			resp, err := h.Handle(context.Background(), events.SQSEvent{Records: []events.SQSMessage{m}})
			if err != nil || len(resp.BatchItemFailures) != 0 {
				t.Fatalf("err = %v, failures = %v", err, resp.BatchItemFailures)
			}
			if got := len(rec.recorded) == 1; got != tt.want {
				t.Errorf("recorded = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHandleArchive(t *testing.T) {
	tests := []struct {
		name       string
		archiveErr error
		failed     []string
	}{
		{name: "written", failed: []string{"c"}},
		{name: "fails: every valid message is retried", archiveErr: errors.New("bucket unavailable"), failed: []string{"a", "b", "c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := newHandler(map[string]error{"down": errors.New("table unavailable")})
			arch := &fakeArchiver{err: tt.archiveErr}
			h.Archiver = arch
			var ev events.SQSEvent
			for i, b := range []string{body(t, "one", testNow), body(t, "one", testNow), body(t, "down", testNow), "not json"} {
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
			if !slices.Equal(failed, tt.failed) {
				t.Errorf("failed = %v, want %v", failed, tt.failed)
			}
			// One write, with the duplicate and without the invalid message.
			if want := []string{"one", "one", "down"}; len(arch.writes) != 1 || !slices.Equal(arch.writes[0], want) {
				t.Errorf("writes = %v, want one of %v", arch.writes, want)
			}
		})
	}
}

func TestHandleNothingToArchive(t *testing.T) {
	h, _ := newHandler(nil)
	arch := &fakeArchiver{}
	h.Archiver = arch
	ev := events.SQSEvent{Records: []events.SQSMessage{{MessageId: "a", Body: "not json"}}}
	if _, err := h.Handle(context.Background(), ev); err != nil || len(arch.writes) != 0 {
		t.Fatalf("err = %v, writes = %v", err, arch.writes)
	}
}
