package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/readmodel"
)

type fakeReadModel struct {
	snapshot *readmodel.Snapshot
	err      error
}

func (f fakeReadModel) Snapshot(context.Context) (*readmodel.Snapshot, error) {
	return f.snapshot, f.err
}

func TestReadEndpoints(t *testing.T) {
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	full := fakeReadModel{snapshot: &readmodel.Snapshot{
		GeneratedAt: at,
		Accounts:    []readmodel.Account{{AccountID: "acct-test", Status: readmodel.StatusOK}},
		Incidents: []readmodel.Incident{
			{ID: "INC-open", Status: "open", OpenedAt: at},
			{ID: "INC-resolved", Status: "resolved", OpenedAt: at, ResolvedAt: &at},
		},
	}}
	empty := fakeReadModel{snapshot: &readmodel.Snapshot{
		GeneratedAt: at, Truncated: true, Accounts: []readmodel.Account{}, Incidents: []readmodel.Incident{},
	}}
	broken := fakeReadModel{err: errors.New("test secret table name")}

	tests := []struct {
		name    string
		model   ReadModel
		method  string
		target  string
		status  int
		want    []string
		without []string
	}{
		{
			"accounts", full, "GET", "/v1/accounts", 200,
			[]string{
				`{"generated_at":"2026-01-02T12:00:00Z","truncated":false,"accounts":[{"account_id":"acct-test","status":"ok"`,
				`"last_seen_at":null,"inactive_seconds":null`, `"p95_latency_ms":null`,
			}, nil,
		},
		{"incidents", full, "GET", "/v1/incidents", 200, []string{"INC-open", "INC-resolved", `"resolved_at":null`}, nil},
		{"open only", full, "GET", "/v1/incidents?status=open", 200, []string{"INC-open"}, []string{"INC-resolved"}},
		{"resolved only", full, "GET", "/v1/incidents?status=resolved", 200, []string{"INC-resolved"}, []string{"INC-open"}},
		{"no accounts", empty, "GET", "/v1/accounts", 200, []string{`"truncated":true,"accounts":[]`}, nil},
		{"no incidents", empty, "GET", "/v1/incidents", 200, []string{`"incidents":[]`}, nil},
		{"head", full, "HEAD", "/v1/accounts", 200, nil, nil},
		{"unknown status", full, "GET", "/v1/incidents?status=closed", 400, []string{`"invalid_request"`}, nil},
		{"empty status", full, "GET", "/v1/incidents?status=", 400, nil, nil},
		{"two statuses", full, "GET", "/v1/incidents?status=open&status=open", 400, nil, nil},
		{"unknown parameter", full, "GET", "/v1/incidents?limit=1", 400, nil, nil},
		{"bad query", full, "GET", "/v1/incidents?status=%zz", 400, nil, nil},
		{"accounts parameter", full, "GET", "/v1/accounts?status=open", 400, []string{`"invalid_request"`}, nil},
		{"post accounts", full, "POST", "/v1/accounts", 405, []string{`"method_not_allowed"`}, nil},
		{"delete incidents", full, "DELETE", "/v1/incidents", 405, nil, nil},
		{"store down", broken, "GET", "/v1/accounts", 503, []string{`"unavailable"`}, []string{"secret"}},
		{"store down, incidents", broken, "GET", "/v1/incidents", 503, []string{`"unavailable"`}, []string{"secret"}},
		{"not configured", nil, "GET", "/v1/accounts", 404, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h := SecurityHeaders(New(Options{ReadModel: tt.model}))
			h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.target, nil))
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q", got)
			}
			if rec.Code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow = %q", rec.Header().Get("Allow"))
			}
			for _, s := range tt.want {
				if !strings.Contains(rec.Body.String(), s) {
					t.Errorf("body lacks %s: %s", s, rec.Body)
				}
			}
			for _, s := range tt.without {
				if strings.Contains(rec.Body.String(), s) {
					t.Errorf("body has %s: %s", s, rec.Body)
				}
			}
		})
	}
}
