package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const testToken = "test-ingest-token-value"

func TestGenerate(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("x", 3600))
	tests := []struct {
		status string
		want   []string
	}{
		{"ok", []string{"ok", "ok", "ok"}},
		{"error", []string{"error", "error", "error"}},
		{"mixed", []string{"ok", "error", "ok"}},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			events := generate(now, "acct-test", tt.status, len(tt.want))
			var got []string
			ids := map[string]bool{}
			for _, e := range events {
				got = append(got, e.Status)
				ids[e.EventID] = true
				if err := e.Validate(now); err != nil {
					t.Errorf("invalid event: %v", err)
				}
				if e.AccountID != "acct-test" || !strings.HasSuffix(e.OccurredAt, "Z") {
					t.Errorf("unexpected event: %+v", e)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("statuses = %v, want %v", got, tt.want)
			}
			if len(ids) != len(tt.want) {
				t.Errorf("ids are not unique: %v", ids)
			}
		})
	}
}

// server records the event ids of every request and answers with status.
func server(t *testing.T, status int, requests *[][]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("missing or wrong Authorization header")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong Content-Type")
		}
		var batch telemetry.Batch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Errorf("decoding body: %v", err)
		}
		var ids []string
		for _, e := range batch.Events {
			ids = append(ids, e.EventID)
		}
		*requests = append(*requests, ids)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "{\"reply\":true}\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRun(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		status  int
		sizes   []int
		wantErr bool
	}{
		{"default", nil, http.StatusAccepted, []int{3}, false},
		{"chunked", []string{"-n", "250"}, http.StatusAccepted, []int{100, 100, 50}, false},
		{"duplicate", []string{"-n", "101", "-dup"}, http.StatusAccepted, []int{100, 1, 100, 1}, false},
		{"rejected", []string{"-n", "250"}, http.StatusUnauthorized, []int{100}, true},
		{"unavailable", nil, http.StatusServiceUnavailable, []int{3}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests [][]string
			srv := server(t, tt.status, &requests)
			var out strings.Builder
			args := append([]string{"-url", srv.URL + "/"}, tt.args...)
			err := run(context.Background(), args, func(string) string { return testToken }, &out)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			var sizes []int
			for _, ids := range requests {
				sizes = append(sizes, len(ids))
			}
			if !slices.Equal(sizes, tt.sizes) {
				t.Fatalf("request sizes = %v, want %v", sizes, tt.sizes)
			}
			if got := strings.Count(out.String(), "{\"reply\":true}\n"); got != len(tt.sizes) {
				t.Errorf("printed %d replies, want %d: %q", got, len(tt.sizes), out.String())
			}
			if strings.Contains(out.String(), testToken) {
				t.Error("output contains the token")
			}
			if tt.name == "duplicate" {
				if !slices.Equal(requests[0], requests[2]) || !slices.Equal(requests[1], requests[3]) {
					t.Error("duplicate pass sent different event ids")
				}
			}
		})
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		token string
	}{
		{"no token", nil, ""},
		{"bad status", []string{"-status", "nope"}, testToken},
		{"zero events", []string{"-n", "0"}, testToken},
		{"negative age", []string{"-ago", "-1m"}, testToken},
		{"too old", []string{"-ago", "168h"}, testToken},
		{"extra argument", []string{"more"}, testToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(context.Background(), tt.args, func(string) string { return tt.token }, io.Discard)
			if err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestRunBackdates(t *testing.T) {
	var occurred []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch telemetry.Batch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Errorf("decoding body: %v", err)
		}
		for _, e := range batch.Events {
			occurred = append(occurred, e.OccurredAt)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	args := []string{"-url", srv.URL, "-n", "1", "-ago", "1h"}
	if err := run(context.Background(), args, func(string) string { return testToken }, io.Discard); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, occurred[0])
	if age := time.Since(at); err != nil || age < time.Hour || age > time.Hour+time.Minute {
		t.Fatalf("occurred %s ago, err %v", age, err)
	}
}
