package telemetry

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 21, 10, 5, 0, 0, time.UTC)

func validEvent() Event {
	latency := 120
	return Event{
		EventID:    "tel-demo-0001",
		AccountID:  "acct-demo-001",
		Type:       TypeAPICall,
		Status:     StatusOK,
		LatencyMS:  &latency,
		OccurredAt: testNow.Format(time.RFC3339),
		Endpoint:   "/v1/payments",
	}
}

func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var verr ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error %v (%T) is not a ValidationError", err, err)
	}
	var fields []string
	for _, f := range verr {
		fields = append(fields, f.Field)
	}
	return fields
}

func TestEventValidate(t *testing.T) {
	latency := func(v int) func(*Event) { return func(e *Event) { e.LatencyMS = &v } }
	at := func(d time.Duration) func(*Event) {
		return func(e *Event) { e.OccurredAt = testNow.Add(d).Format(time.RFC3339Nano) }
	}
	tests := []struct {
		name string
		edit func(*Event)
		want string // invalid field, empty when valid
	}{
		{"valid", func(*Event) {}, ""},
		{"login without latency", func(e *Event) { e.Type, e.LatencyMS = TypeLogin, nil }, ""},
		{"login with latency", func(e *Event) { e.Type = TypeLogin }, ""},
		{"error status", func(e *Event) { e.Status = StatusError }, ""},
		{"no endpoint", func(e *Event) { e.Endpoint = "" }, ""},
		{"latency zero", latency(0), ""},
		{"latency max", latency(MaxLatencyMS), ""},
		{"max lengths", func(e *Event) {
			e.EventID = strings.Repeat("e", MaxEventIDLen)
			e.AccountID = strings.Repeat("a", MaxAccountIDLen)
			e.Endpoint = strings.Repeat("é", MaxEndpointLen) // characters, not bytes
		}, ""},
		{"event id with colon", func(e *Event) { e.EventID = "tel:demo_1.a-b" }, ""},
		{"offset and fraction", func(e *Event) { e.OccurredAt = "2026-12-21T07:05:00.5-03:00" }, ""},
		{"nanoseconds", func(e *Event) { e.OccurredAt = "2026-12-21T07:05:00.500000000-03:00" }, ""},
		{"edge of future", at(MaxFutureSkew), ""},
		{"edge of age", at(-MaxAge), ""},

		{"missing event_id", func(e *Event) { e.EventID = "" }, "event_id"},
		{"long event_id", func(e *Event) { e.EventID = strings.Repeat("e", MaxEventIDLen+1) }, "event_id"},
		{"bad event_id", func(e *Event) { e.EventID = "has space" }, "event_id"},
		{"event_id newline", func(e *Event) { e.EventID = "tel-1\n" }, "event_id"},
		{"missing account_id", func(e *Event) { e.AccountID = "" }, "account_id"},
		{"long account_id", func(e *Event) { e.AccountID = strings.Repeat("a", MaxAccountIDLen+1) }, "account_id"},
		{"colon in account_id", func(e *Event) { e.AccountID = "acct:1" }, "account_id"},
		{"missing type", func(e *Event) { e.Type = "" }, "type"},
		{"bad type", func(e *Event) { e.Type = "logout" }, "type"},
		{"missing status", func(e *Event) { e.Status = "" }, "status"},
		{"bad status", func(e *Event) { e.Status = "OK" }, "status"},
		{"api_call without latency", func(e *Event) { e.LatencyMS = nil }, "latency_ms"},
		{"negative latency", latency(-1), "latency_ms"},
		{"latency too high", latency(MaxLatencyMS + 1), "latency_ms"},
		{"missing occurred_at", func(e *Event) { e.OccurredAt = "" }, "occurred_at"},
		{"date only", func(e *Event) { e.OccurredAt = "2026-12-21" }, "occurred_at"},
		{"no zone", func(e *Event) { e.OccurredAt = "2026-12-21T10:00:00" }, "occurred_at"},
		{"one digit hour", func(e *Event) { e.OccurredAt = "2026-12-21T9:00:00Z" }, "occurred_at"},
		{"fraction too long", func(e *Event) { e.OccurredAt = "2026-12-21T07:05:00.5000000000-03:00" }, "occurred_at"},
		{"impossible date", func(e *Event) { e.OccurredAt = "2026-12-32T10:00:00Z" }, "occurred_at"},
		{"too far in the future", at(MaxFutureSkew + time.Second), "occurred_at"},
		{"too old", at(-MaxAge - time.Second), "occurred_at"},
		{"long endpoint", func(e *Event) { e.Endpoint = strings.Repeat("x", MaxEndpointLen+1) }, "endpoint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validEvent()
			tt.edit(&e)
			var want []string
			if tt.want != "" {
				want = []string{tt.want}
			}
			if got := fieldsOf(t, e.Validate(testNow)); !slices.Equal(got, want) {
				t.Errorf("invalid fields = %v, want %v", got, want)
			}
		})
	}
}

func TestEventValidateReportsEveryField(t *testing.T) {
	got := fieldsOf(t, Event{}.Validate(testNow))
	want := []string{"event_id", "account_id", "type", "status", "occurred_at"}
	if !slices.Equal(got, want) {
		t.Errorf("invalid fields = %v, want %v", got, want)
	}
}

func TestBatchValidate(t *testing.T) {
	events := func(n int) []Event {
		out := make([]Event, n)
		for i := range out {
			out[i] = validEvent()
		}
		return out
	}
	for _, n := range []int{1, MaxBatchSize} {
		if err := (Batch{Events: events(n)}).Validate(testNow); err != nil {
			t.Errorf("%d events: %v", n, err)
		}
	}
	for _, n := range []int{0, MaxBatchSize + 1} {
		got := fieldsOf(t, Batch{Events: events(n)}.Validate(testNow))
		if !slices.Equal(got, []string{"events"}) {
			t.Errorf("%d events: invalid fields = %v", n, got)
		}
	}

	bad := events(4)
	bad[1].Status = "nope"
	bad[3].AccountID = ""
	var berr BatchError
	if err := (Batch{Events: bad}).Validate(testNow); !errors.As(err, &berr) {
		t.Fatalf("error = %v, want BatchError", err)
	}
	if len(berr) != 2 || berr[0].Index != 1 || berr[0].Errors[0].Field != "status" ||
		berr[1].Index != 3 || berr[1].Errors[0].Field != "account_id" {
		t.Errorf("unexpected errors: %v", berr)
	}
}
