package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/analytics"
)

type analyticsFake struct{ err error }

func (f analyticsFake) TopErrors(context.Context, analytics.Range) (*analytics.Result, error) {
	return &analytics.Result{}, f.err
}

func TestGetTopErrors(t *testing.T) {
	const good = "?from=2026-01-02&to=2026-01-02"
	tests := []struct {
		name, method, query string
		err                 error
		status              int
		retry, body         string
	}{
		{"ok", "GET", good, nil, 200, "", `"from":"2026-01-02"`},
		{"bad request", "GET", "?from=zzz&to=2026-01-02", nil, 400, "", "invalid_request"},
		{"limit", "GET", good, analytics.ErrLimitReached, 429, "60", "daily_limit_reached"},
		{"store error", "GET", good, errors.New("boom"), 503, retryAfterSeconds, "unavailable"},
		{"method", "POST", good, nil, 405, "", "method_not_allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New(Options{
				Analytics: analyticsFake{tt.err},
				Now:       func() time.Time { return time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC) },
			})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), tt.method, "/v1/analytics/top-errors"+tt.query, nil))
			body := w.Body.String()
			if w.Code != tt.status || w.Header().Get("Retry-After") != tt.retry || !strings.Contains(body, tt.body) ||
				strings.Contains(body, "boom") || strings.Contains(body, "zzz") {
				t.Fatalf("%d, Retry-After %q, %s", w.Code, w.Header().Get("Retry-After"), body)
			}
		})
	}
	w := httptest.NewRecorder()
	New(Options{}).ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/analytics/top-errors", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("without the option: %d", w.Code)
	}
}
