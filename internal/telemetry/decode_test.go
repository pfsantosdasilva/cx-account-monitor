package telemetry

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const eventJSON = `{"event_id":"tel-demo-0001","account_id":"acct-demo-001","type":"login","status":"ok","occurred_at":"2026-12-21T10:00:00Z"}`

func batchJSON(n int) string {
	return `{"events":[` + strings.TrimSuffix(strings.Repeat(eventJSON+",", n), ",") + `]}`
}

// with adds a member to eventJSON.
func with(member string) string {
	return strings.TrimSuffix(eventJSON, "}") + "," + member + "}"
}

func TestDecode(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       int
	}{
		{"single", eventJSON, 1},
		{"single with trailing space", eventJSON + " \n\t", 1},
		{"batch of one", batchJSON(1), 1},
		{"full batch", batchJSON(MaxBatchSize), MaxBatchSize},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events, err := Decode(strings.NewReader(tt.body))
			if err != nil || len(events) != tt.want {
				t.Fatalf("Decode = %d events, %v; want %d", len(events), err, tt.want)
			}
			if events[0].EventID != "tel-demo-0001" || events[0].LatencyMS != nil {
				t.Errorf("unexpected event: %+v", events[0])
			}
		})
	}
}

func TestDecodeInvalidJSON(t *testing.T) {
	for name, body := range map[string]string{
		"empty":            "",
		"malformed":        `{"event_id":`,
		"not json":         `hello`,
		"array":            `[` + eventJSON + `]`,
		"string":           `"x"`,
		"null":             `null`,
		"trailing garbage": eventJSON + `x`,
		"second object":    eventJSON + eventJSON,
		"stray brace":      batchJSON(1) + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(body)); !errors.Is(err, ErrInvalidJSON) {
				t.Errorf("error = %v, want ErrInvalidJSON", err)
			}
		})
	}
}

func TestDecodeRequestErrors(t *testing.T) {
	for _, tt := range []struct{ name, body, field string }{
		{"empty batch", `{"events":[]}`, "events"},
		{"null events", `{"events":null}`, "events"},
		{"too many events", batchJSON(MaxBatchSize + 1), "events"},
		{"events not an array", `{"events":{}}`, "events"},
		{"item not an object", `{"events":[1]}`, "events"},
		{"unknown batch field", `{"events":[],"extra":1}`, "extra"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode(strings.NewReader(tt.body))
			if got := fieldsOf(t, err); len(got) != 1 || got[0] != tt.field {
				t.Errorf("invalid fields = %v, want [%s]", got, tt.field)
			}
		})
	}
}

func TestDecodeItemErrors(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		index      int
		field      string
	}{
		{"unknown field", with(`"extra":1`), 0, "extra"},
		{"wrong case field", with(`"Status":"ok"`), 0, "Status"},
		{"null field", with(`"endpoint":null`), 0, "endpoint"},
		{"string latency", with(`"latency_ms":"5"`), 0, "latency_ms"},
		{"fractional latency", with(`"latency_ms":1.5`), 0, "latency_ms"},
		{"numeric endpoint", with(`"endpoint":5`), 0, "endpoint"},
		{"second item", `{"events":[` + eventJSON + `,` + with(`"extra":1`) + `]}`, 1, "extra"},
		{"null item", `{"events":[` + eventJSON + `,null]}`, 1, "events"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode(strings.NewReader(tt.body))
			var berr BatchError
			if !errors.As(err, &berr) {
				t.Fatalf("error = %v, want BatchError", err)
			}
			if len(berr) != 1 || berr[0].Index != tt.index || len(berr[0].Errors) != 1 || berr[0].Errors[0].Field != tt.field {
				t.Errorf("errors = %v, want index %d field %s", berr, tt.index, tt.field)
			}
		})
	}
}

func TestDecodeKeepsReadError(t *testing.T) {
	// Over the limit both inside the object and in the data after it.
	for _, body := range []string{batchJSON(2), eventJSON + strings.Repeat(" ", 1000)} {
		limited := http.MaxBytesReader(httptest.NewRecorder(), readCloser{strings.NewReader(body)}, int64(len(eventJSON)))
		_, err := Decode(limited)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			t.Errorf("error = %v, want *http.MaxBytesError", err)
		}
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }
