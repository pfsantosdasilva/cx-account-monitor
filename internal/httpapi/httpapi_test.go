package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeChecker struct {
	err   error
	block bool
	calls int
}

func (*fakeChecker) Name() string { return "fake" }

func (f *fakeChecker) Check(ctx context.Context) error {
	f.calls++
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func serve(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), method, path, nil))
	return rec
}

func TestRoutes(t *testing.T) {
	down := errors.New("secret-internal-detail")
	tests := []struct {
		name     string
		method   string
		path     string
		checkers []Checker
		status   int
		body     string
	}{
		{"healthz ignores dependencies", "GET", "/healthz", []Checker{&fakeChecker{err: down}}, 200, `{"status":"ok","version":"dev"}`},
		{"ready", "GET", "/readyz", []Checker{&fakeChecker{}, &fakeChecker{}}, 200, `{"status":"ready"}`},
		{"one dependency down", "GET", "/readyz", []Checker{&fakeChecker{}, &fakeChecker{err: down}}, 503, `{"status":"unavailable"}`},
		{"dependency hangs", "GET", "/readyz", []Checker{&fakeChecker{block: true}}, 503, `{"status":"unavailable"}`},
		{"unknown path", "GET", "/nope", nil, 404, `{"error":{"code":"not_found","message":"Resource not found"}}`},
		{"root", "GET", "/", nil, 404, `{"error":{"code":"not_found","message":"Resource not found"}}`},
		{"wrong method healthz", "POST", "/healthz", nil, 405, `{"error":{"code":"method_not_allowed","message":"Method not allowed"}}`},
		{"wrong method readyz", "DELETE", "/readyz", nil, 405, `{"error":{"code":"method_not_allowed","message":"Method not allowed"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New(Options{Checkers: tt.checkers, CheckTimeout: 20 * time.Millisecond, Logger: quiet()})
			rec := serve(h, tt.method, tt.path)
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d", rec.Code, tt.status)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tt.body {
				t.Fatalf("body %s, want %s", got, tt.body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" || !json.Valid(rec.Body.Bytes()) {
				t.Fatalf("content type %q", ct)
			}
			if tt.status == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Fatalf("Allow = %q", rec.Header().Get("Allow"))
			}
		})
	}
}

func TestReadyzCache(t *testing.T) {
	tests := []struct {
		name  string
		ttl   time.Duration
		calls int
	}{
		{"result is reused", time.Minute, 1},
		{"caching disabled", -1, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &fakeChecker{}
			h := New(Options{Checkers: []Checker{c}, ReadyTTL: tt.ttl, Logger: quiet()})
			for range 3 {
				serve(h, "GET", "/readyz")
			}
			if c.calls != tt.calls {
				t.Fatalf("calls = %d, want %d", c.calls, tt.calls)
			}
		})
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(New(Options{}))
	for _, path := range []string{"/healthz", "/nope"} {
		got := serve(h, "GET", path).Header()
		for _, kv := range securityDefaults {
			if got.Get(kv[0]) != kv[1] {
				t.Fatalf("%s: %s = %q, want %q", path, kv[0], got.Get(kv[0]), kv[1])
			}
		}
	}
}
