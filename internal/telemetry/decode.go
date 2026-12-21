package telemetry

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// ErrInvalidJSON means the body is not exactly one JSON object.
var ErrInvalidJSON = errors.New("invalid JSON")

// Decode reads one event object or {"events":[...]} and returns the events. It
// checks the JSON shape only (syntax, field names and types, batch size); call
// Batch.Validate for the values.
//
// Errors are ErrInvalidJSON (also wrapping any read error, such as
// *http.MaxBytesError), a ValidationError for the request itself, or a
// BatchError for single events.
func Decode(r io.Reader) ([]Event, error) {
	dec := json.NewDecoder(r)
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidJSON, err)
	}
	if top == nil {
		return nil, fmt.Errorf("%w: body must be an object", ErrInvalidJSON)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("data after the JSON object")
		}
		return nil, fmt.Errorf("%w: %w", ErrInvalidJSON, err)
	}

	items := []map[string]json.RawMessage{top}
	if raw, isBatch := top["events"]; isBatch {
		var errs ValidationError
		for key := range top {
			if key != "events" {
				errs = append(errs, FieldError{Field: key, Message: "unknown field"})
			}
		}
		if errs != nil {
			sortByField(errs)
			return nil, errs
		}
		items = nil
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, ValidationError{{Field: "events", Message: "must be an array of objects"}}
		}
		if err := checkBatchSize(len(items)); err != nil {
			return nil, err
		}
	}

	events := make([]Event, len(items))
	var errs BatchError
	for i, item := range items {
		e, fields := decodeEvent(item)
		if fields != nil {
			errs = append(errs, ItemError{Index: i, Errors: fields})
		}
		events[i] = e
	}
	if errs != nil {
		return nil, errs
	}
	return events, nil
}

func decodeEvent(item map[string]json.RawMessage) (Event, ValidationError) {
	var e Event
	if item == nil {
		return e, ValidationError{{Field: "events", Message: "item must be an object"}}
	}
	// The allowed keys, matched exactly: encoding/json would match them
	// case-insensitively, so DisallowUnknownFields is not strict enough.
	targets := map[string]any{
		"event_id":    &e.EventID,
		"account_id":  &e.AccountID,
		"type":        &e.Type,
		"status":      &e.Status,
		"latency_ms":  &e.LatencyMS,
		"occurred_at": &e.OccurredAt,
		"endpoint":    &e.Endpoint,
	}
	var errs ValidationError
	for key, raw := range item {
		var message string
		target, known := targets[key]
		switch {
		case !known:
			message = "unknown field"
		case bytes.Equal(raw, []byte("null")):
			message = "must not be null"
		case json.Unmarshal(raw, target) != nil:
			message = "must be a string"
			if key == "latency_ms" {
				message = "must be an integer"
			}
		}
		if message != "" {
			errs = append(errs, FieldError{Field: key, Message: message})
		}
	}
	sortByField(errs)
	return e, errs
}

// sortByField makes messages stable, as map iteration order is random.
func sortByField(errs ValidationError) {
	slices.SortFunc(errs, func(a, b FieldError) int { return cmp.Compare(a.Field, b.Field) })
}
