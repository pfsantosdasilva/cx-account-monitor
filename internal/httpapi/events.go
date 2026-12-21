package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	maxEventsBody = 256 << 10
	// retryAfterSeconds is sent with a 503 when events could not be queued.
	retryAfterSeconds = "5"
)

// apiError is the error shape of the API, with the optional details of a
// rejected ingest request.
type apiError struct {
	Code    string                    `json:"code"`
	Message string                    `json:"message"`
	Details telemetry.ValidationError `json:"details,omitempty"` // invalid fields of the request
	Events  telemetry.BatchError      `json:"events,omitempty"`  // invalid events, by index
}

// postEvents accepts one event or a batch and queues it. A request with any
// invalid event is rejected as a whole, so the client never has to work out
// which part was taken.
func (a *api) postEvents(w http.ResponseWriter, r *http.Request) {
	count := 0
	reject := func(ctx context.Context, status int, e apiError) {
		a.logIngest(ctx, slog.LevelInfo, status, e.Code, count)
		writeJSON(w, status, map[string]apiError{"error": e})
	}

	if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		reject(r.Context(), http.StatusUnauthorized, apiError{Code: "unauthorized", Message: "Missing or invalid token"})
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		reject(r.Context(), http.StatusUnsupportedMediaType, apiError{Code: "unsupported_media_type", Message: "Content-Type must be application/json"})
		return
	}

	events, err := telemetry.Decode(http.MaxBytesReader(w, r.Body, maxEventsBody))
	if err == nil {
		count = len(events)
		err = telemetry.Batch{Events: events}.Validate(a.opts.Now())
	}
	if err != nil {
		var (
			tooLarge *http.MaxBytesError
			fields   telemetry.ValidationError
			items    telemetry.BatchError
		)
		switch {
		case errors.As(err, &tooLarge): // before ErrInvalidJSON, which wraps it
			reject(r.Context(), http.StatusRequestEntityTooLarge, apiError{Code: "payload_too_large", Message: "Body must be at most 256 KiB"})
		case errors.As(err, &items):
			reject(r.Context(), http.StatusBadRequest, apiError{Code: "invalid_events", Message: "Some events are invalid; none were accepted", Events: items})
		case errors.As(err, &fields):
			reject(r.Context(), http.StatusBadRequest, apiError{Code: "invalid_request", Message: "The request is invalid", Details: fields})
		default:
			reject(r.Context(), http.StatusBadRequest, apiError{Code: "invalid_json", Message: "Body must be one JSON object"})
		}
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), a.opts.PublishTimeout)
	defer cancel()
	if err := a.opts.Publisher.Publish(ctx, events); err != nil {
		a.logIngest(r.Context(), slog.LevelError, http.StatusServiceUnavailable, "unavailable", count,
			slog.String("error", err.Error()))
		w.Header().Set("Retry-After", retryAfterSeconds)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "retry later")
		return
	}
	a.logIngest(r.Context(), slog.LevelInfo, http.StatusAccepted, "accepted", count)
	writeJSON(w, http.StatusAccepted, map[string]int{"accepted": count})
}

// logIngest writes the one log line of an ingest request.
func (a *api) logIngest(ctx context.Context, level slog.Level, status int, outcome string, count int, extra ...slog.Attr) {
	attrs := append([]slog.Attr{
		slog.Int("status", status), slog.String("outcome", outcome), slog.Int("count", count),
	}, extra...)
	a.opts.Logger.LogAttrs(ctx, level, "ingest", attrs...)
}

// authorized checks the bearer token. Digests are compared so that the time
// taken does not depend on the token, not even on its length.
func (a *api) authorized(r *http.Request) bool {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || a.opts.IngestToken == "" {
		return false
	}
	got := sha256.Sum256([]byte(token))
	want := sha256.Sum256([]byte(a.opts.IngestToken))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}
