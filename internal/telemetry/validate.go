package telemetry

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	eventIDPattern   = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	accountIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// time.Parse alone accepts some non-RFC 3339 forms, such as a one-digit hour.
	dateTimePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
)

// maxDateTimeLen is the longest RFC 3339 value with nanoseconds and an offset,
// e.g. 2026-12-21T10:00:00.123456789+01:00; longer fractions would let one
// event fill a whole request.
const maxDateTimeLen = len("2026-12-21T10:00:00.123456789+01:00")

// FieldError is one invalid field of an event or request.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

// ValidationError lists every invalid field of one event or request.
type ValidationError []FieldError

func (e ValidationError) Error() string {
	msgs := make([]string, len(e))
	for i, f := range e {
		msgs[i] = f.Error()
	}
	return strings.Join(msgs, "; ")
}

// ItemError is the invalid fields of the event at Index (0 for a single event).
type ItemError struct {
	Index  int             `json:"index"`
	Errors ValidationError `json:"errors"`
}

// BatchError lists the invalid events of a request, in index order.
type BatchError []ItemError

func (e BatchError) Error() string {
	msgs := make([]string, len(e))
	for i, item := range e {
		msgs[i] = fmt.Sprintf("event %d: %s", item.Index, item.Errors.Error())
	}
	return strings.Join(msgs, "; ")
}

// Time returns OccurredAt parsed as RFC 3339.
func (e Event) Time() (time.Time, error) {
	if len(e.OccurredAt) > maxDateTimeLen || !dateTimePattern.MatchString(e.OccurredAt) {
		return time.Time{}, fmt.Errorf("not an RFC 3339 date-time: %q", e.OccurredAt)
	}
	return time.Parse(time.RFC3339, e.OccurredAt)
}

// Validate checks every rule of the contract and the time window around now.
// The returned error is a ValidationError.
func (e Event) Validate(now time.Time) error {
	var errs ValidationError
	add := func(field, message string) {
		errs = append(errs, FieldError{Field: field, Message: message})
	}
	id := func(field, value string, maxLen int, pattern *regexp.Regexp) {
		switch {
		case value == "":
			add(field, "is required")
		case utf8.RuneCountInString(value) > maxLen:
			add(field, fmt.Sprintf("must be at most %d characters", maxLen))
		case !pattern.MatchString(value):
			add(field, "has characters that are not allowed")
		}
	}
	oneOf := func(field, value, a, b string) {
		switch value {
		case a, b:
		case "":
			add(field, "is required")
		default:
			add(field, fmt.Sprintf("must be %q or %q", a, b))
		}
	}

	id("event_id", e.EventID, MaxEventIDLen, eventIDPattern)
	id("account_id", e.AccountID, MaxAccountIDLen, accountIDPattern)
	oneOf("type", e.Type, TypeAPICall, TypeLogin)
	oneOf("status", e.Status, StatusOK, StatusError)

	switch {
	case e.LatencyMS == nil:
		if e.Type == TypeAPICall {
			add("latency_ms", "is required for api_call")
		}
	case *e.LatencyMS < 0 || *e.LatencyMS > MaxLatencyMS:
		add("latency_ms", fmt.Sprintf("must be between 0 and %d", MaxLatencyMS))
	}

	if e.OccurredAt == "" {
		add("occurred_at", "is required")
	} else if at, err := e.Time(); err != nil {
		add("occurred_at", "must be an RFC 3339 date-time")
	} else if at.After(now.Add(MaxFutureSkew)) {
		add("occurred_at", fmt.Sprintf("must not be more than %s in the future", MaxFutureSkew))
	} else if at.Before(now.Add(-MaxAge)) {
		add("occurred_at", fmt.Sprintf("must not be older than %s", MaxAge))
	}

	if utf8.RuneCountInString(e.Endpoint) > MaxEndpointLen {
		add("endpoint", fmt.Sprintf("must be at most %d characters", MaxEndpointLen))
	}

	if errs != nil {
		return errs
	}
	return nil
}

// Validate checks the batch size and every event. It returns a ValidationError
// for a bad size and a BatchError for bad events.
func (b Batch) Validate(now time.Time) error {
	if err := checkBatchSize(len(b.Events)); err != nil {
		return err
	}
	var errs BatchError
	for i, e := range b.Events {
		if err := e.Validate(now); err != nil {
			var fields ValidationError
			if !errors.As(err, &fields) {
				return fmt.Errorf("validating event %d: %w", i, err)
			}
			errs = append(errs, ItemError{Index: i, Errors: fields})
		}
	}
	if errs != nil {
		return errs
	}
	return nil
}

func checkBatchSize(n int) error {
	if n < 1 || n > MaxBatchSize {
		return ValidationError{{Field: "events", Message: fmt.Sprintf("must have between 1 and %d items", MaxBatchSize)}}
	}
	return nil
}
