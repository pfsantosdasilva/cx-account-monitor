// Package ingest is the client of POST /v1/events, shared by the commands that
// send telemetry.
package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	// RequestTimeout is the longest one attempt should take.
	RequestTimeout  = 10 * time.Second
	maxResponseBody = 64 << 10

	attempts        = 4
	defaultBackoff  = 200 * time.Millisecond
	defaultMaxDelay = 5 * time.Second
)

// Client sends events to one API.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	Token   string
	// Backoff is the first delay between attempts of Send, doubled after each;
	// MaxDelay bounds what a Retry-After header can ask for. Zero means the
	// defaults.
	Backoff  time.Duration
	MaxDelay time.Duration
	// Observe, if set, is told how long each answered attempt took.
	Observe func(time.Duration)
}

// Reply is the answer to one request.
type Reply struct {
	Status     int
	Body       []byte
	RetryAfter time.Duration
}

// OK reports whether the events were accepted.
func (r Reply) OK() bool { return r.Status >= 200 && r.Status <= 299 }

// Rejected reports whether the request can never succeed as it is.
func (r Reply) Rejected() bool {
	return r.Status >= 400 && r.Status <= 499 && r.Status != http.StatusTooManyRequests
}

// Post sends one request, once. A status outside 2xx is not an error here.
func (c *Client) Post(ctx context.Context, events []telemetry.Event) (Reply, error) {
	body, err := json.Marshal(telemetry.Batch{Events: events})
	if err != nil {
		return Reply{}, fmt.Errorf("encoding events: %w", err)
	}
	url := strings.TrimRight(c.BaseURL, "/") + "/v1/events"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return Reply{}, fmt.Errorf("reading response: %w", err)
	}
	if c.Observe != nil {
		c.Observe(time.Since(start))
	}
	reply := Reply{Status: resp.StatusCode, Body: data}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		reply.RetryAfter = time.Duration(s) * time.Second
	}
	return reply, nil
}

// Send is Post with a bounded number of attempts for what can pass: network
// errors, 429 and 5xx. Repeating is safe because events are deduplicated by
// event_id. The error is nil only if the events were accepted.
func (c *Client) Send(ctx context.Context, events []telemetry.Event) (Reply, error) {
	backoff, maxDelay := c.Backoff, c.MaxDelay
	if backoff <= 0 {
		backoff = defaultBackoff
	}
	if maxDelay <= 0 {
		maxDelay = defaultMaxDelay
	}
	for attempt := 1; ; attempt++ {
		reply, err := c.Post(ctx, events)
		if err == nil {
			if reply.OK() {
				return reply, nil
			}
			err = fmt.Errorf("request failed with status %d", reply.Status)
		}
		if reply.Rejected() || attempt == attempts || ctx.Err() != nil {
			return reply, err
		}
		// Jitter keeps concurrent senders from retrying together.
		delay := backoff<<(attempt-1) + rand.N(backoff) //nolint:gosec // not a secret
		delay = max(delay, min(reply.RetryAfter, maxDelay))
		select {
		case <-ctx.Done():
			return reply, ctx.Err()
		case <-time.After(delay):
		}
	}
}
