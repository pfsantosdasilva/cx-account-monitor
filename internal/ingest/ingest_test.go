package ingest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// client talks to a server that answers with the statuses in turn, then with
// the last one.
func client(t *testing.T, calls *atomic.Int32, statuses ...int) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(calls.Add(1))
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(statuses[min(n, len(statuses))-1])
	}))
	t.Cleanup(srv.Close)
	return &Client{HTTP: srv.Client(), BaseURL: srv.URL, Token: "test-token", Backoff: time.Millisecond, MaxDelay: time.Millisecond}
}

func TestSend(t *testing.T) {
	tests := []struct {
		name     string
		statuses []int
		calls    int32
		ok       bool
	}{
		{"accepted", []int{202}, 1, true},
		{"recovers", []int{503, 429, 202}, 3, true},
		{"gives up", []int{500}, attempts, false},
		{"bad request", []int{400}, 1, false},
		{"unauthorized", []int{401}, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			reply, err := client(t, &calls, tt.statuses...).Send(context.Background(), []telemetry.Event{{}})
			if (err == nil) != tt.ok || reply.OK() != tt.ok || calls.Load() != tt.calls {
				t.Fatalf("reply %d, err %v, %d calls", reply.Status, err, calls.Load())
			}
		})
	}
}

func TestSendRetriesNetworkErrors(t *testing.T) {
	var tries atomic.Int32
	c := &Client{
		HTTP: &http.Client{Transport: roundTripper(func() (*http.Response, error) {
			tries.Add(1)
			return nil, errors.New("connection refused")
		})},
		BaseURL: "http://api.invalid", Backoff: time.Millisecond,
	}
	if _, err := c.Send(context.Background(), nil); err == nil || tries.Load() != attempts {
		t.Fatalf("err %v after %d tries", err, tries.Load())
	}
}

type roundTripper func() (*http.Response, error)

func (f roundTripper) RoundTrip(*http.Request) (*http.Response, error) { return f() }

func TestSendStopsWhenCancelled(t *testing.T) {
	var calls atomic.Int32
	c := client(t, &calls, 503)
	c.MaxDelay = time.Hour // the server asks for a minute
	ctx, cancel := context.WithCancel(context.Background())
	c.Observe = func(time.Duration) { cancel() }
	start := time.Now()
	if _, err := c.Send(ctx, nil); err == nil || calls.Load() != 1 || time.Since(start) > 10*time.Second {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}
