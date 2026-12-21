package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

type fakePublisher struct {
	err   error
	block bool
	got   []telemetry.Event
}

func (f *fakePublisher) Publish(ctx context.Context, events []telemetry.Event) error {
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	f.got = append(f.got, events...)
	return f.err
}

func TestPostEvents(t *testing.T) {
	const token = "test-ingest-token-xxxx"
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	const event = `{"event_id":"e1","account_id":"acct-1","type":"api_call","status":"ok","latency_ms":5,"occurred_at":"2026-01-02T11:59:00Z"}`
	const login = `{"event_id":"e2","account_id":"acct-1","type":"login","status":"ok","occurred_at":"2026-01-02T11:59:00Z"}`
	batch := func(items ...string) string { return `{"events":[` + strings.Join(items, ",") + `]}` }
	many := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = login
		}
		return batch(items...)
	}

	tests := []struct {
		name      string
		method    string // default POST
		auth      string // default the valid token; "-" sends none
		ctype     string // default application/json; "-" sends none
		body      string
		publisher fakePublisher
		status    int
		want      string // exact response body
		published int
		headers   map[string]string
	}{
		{name: "single event", body: event, status: 202, want: `{"accepted":1}`, published: 1},
		{name: "batch", body: batch(event, login), status: 202, want: `{"accepted":2}`, published: 2},
		{name: "largest batch", body: many(100), status: 202, want: `{"accepted":100}`, published: 100},
		{name: "content type with parameters", ctype: "application/json; charset=utf-8", body: event, status: 202, want: `{"accepted":1}`, published: 1},
		{name: "scheme is case-insensitive", auth: "bearer " + token, body: event, status: 202, want: `{"accepted":1}`, published: 1},
		{
			name: "no token", auth: "-", body: event, status: 401,
			want:    `{"error":{"code":"unauthorized","message":"Missing or invalid token"}}`,
			headers: map[string]string{"WWW-Authenticate": "Bearer"},
		},
		{name: "wrong token", auth: "Bearer " + strings.Repeat("t", 32), body: event, status: 401, want: `{"error":{"code":"unauthorized","message":"Missing or invalid token"}}`},
		{name: "wrong scheme", auth: "Basic " + token, body: event, status: 401, want: `{"error":{"code":"unauthorized","message":"Missing or invalid token"}}`},
		{name: "empty bearer", auth: "Bearer ", body: event, status: 401, want: `{"error":{"code":"unauthorized","message":"Missing or invalid token"}}`},
		{name: "wrong content type", ctype: "text/plain", body: event, status: 415, want: `{"error":{"code":"unsupported_media_type","message":"Content-Type must be application/json"}}`},
		{name: "no content type", ctype: "-", body: event, status: 415, want: `{"error":{"code":"unsupported_media_type","message":"Content-Type must be application/json"}}`},
		{name: "body too large", body: `{"pad":"` + strings.Repeat("x", maxEventsBody) + `"}`, status: 413, want: `{"error":{"code":"payload_too_large","message":"Body must be at most 256 KiB"}}`},
		{name: "too large after the object", body: event + strings.Repeat(" ", maxEventsBody), status: 413, want: `{"error":{"code":"payload_too_large","message":"Body must be at most 256 KiB"}}`},
		{name: "invalid JSON", body: `{"events":`, status: 400, want: `{"error":{"code":"invalid_json","message":"Body must be one JSON object"}}`},
		{name: "empty body", status: 400, want: `{"error":{"code":"invalid_json","message":"Body must be one JSON object"}}`},
		{
			name:   "invalid events by index",
			body:   batch(event, `{"event_id":"e2","account_id":"acct-1","type":"nope","status":"ok","occurred_at":"2026-01-02T11:59:00Z"}`, login, `{"event_id":"e3","account_id":"acct-1","type":"login","status":"ok","occurred_at":"2025-01-01T00:00:00Z"}`),
			status: 400,
			want: `{"error":{"code":"invalid_events","message":"Some events are invalid; none were accepted","events":[` +
				`{"index":1,"errors":[{"field":"type","message":"must be \"api_call\" or \"login\""}]},` +
				`{"index":3,"errors":[{"field":"occurred_at","message":"must not be older than 168h0m0s"}]}]}}`,
		},
		{
			name: "101 events", body: many(101), status: 400,
			want: `{"error":{"code":"invalid_request","message":"The request is invalid","details":[{"field":"events","message":"must have between 1 and 100 items"}]}}`,
		},
		{
			name: "publisher fails", body: event, publisher: fakePublisher{err: errors.New("secret-internal-detail")},
			status: 503, want: `{"error":{"code":"unavailable","message":"retry later"}}`, published: 1,
			headers: map[string]string{"Retry-After": "5"},
		},
		{
			name: "publisher hangs", body: event, publisher: fakePublisher{block: true},
			status: 503, want: `{"error":{"code":"unavailable","message":"retry later"}}`,
			headers: map[string]string{"Retry-After": "5"},
		},
		{
			name: "wrong method", method: "GET", status: 405,
			want:    `{"error":{"code":"method_not_allowed","message":"Method not allowed"}}`,
			headers: map[string]string{"Allow": "POST"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			publisher := tt.publisher
			h := New(Options{
				Publisher: &publisher, IngestToken: token, PublishTimeout: 20 * time.Millisecond,
				Now:    func() time.Time { return now },
				Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
			})
			method, auth, ctype := tt.method, tt.auth, tt.ctype
			if method == "" {
				method = http.MethodPost
			}
			if auth == "" {
				auth = "Bearer " + token
			}
			if ctype == "" {
				ctype = "application/json"
			}
			req := httptest.NewRequestWithContext(context.Background(), method, "/v1/events", strings.NewReader(tt.body))
			if auth != "-" {
				req.Header.Set("Authorization", auth)
			}
			if ctype != "-" {
				req.Header.Set("Content-Type", ctype)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tt.status, rec.Body)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tt.want {
				t.Fatalf("body %s\nwant %s", got, tt.want)
			}
			if len(publisher.got) != tt.published {
				t.Fatalf("published %d, want %d", len(publisher.got), tt.published)
			}
			for k, v := range tt.headers {
				if got := rec.Header().Get(k); got != v {
					t.Fatalf("%s = %q, want %q", k, got, v)
				}
			}
			wantLines := 1
			if method != http.MethodPost {
				wantLines = 0
			}
			if got := strings.Count(logs.String(), "\n"); got != wantLines {
				t.Fatalf("log lines = %d, want %d: %s", got, wantLines, logs.String())
			}
			if strings.Contains(logs.String(), token) {
				t.Fatalf("token logged: %s", logs.String())
			}
		})
	}
}
