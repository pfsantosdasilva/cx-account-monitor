// Command emittelemetry sends sample telemetry to POST /v1/events. The bearer
// token is read from INGEST_TOKEN, never from a flag, and is never printed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

const (
	statusMixed     = "mixed"
	requestTimeout  = 10 * time.Second
	maxResponseBody = 64 << 10
)

type options struct {
	url     string
	token   string
	account string
	status  string
	n       int
	dup     bool
	ago     time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "emittelemetry:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	var o options
	fs := flag.NewFlagSet("emittelemetry", flag.ContinueOnError)
	fs.StringVar(&o.url, "url", "http://127.0.0.1:8080", "API base URL")
	fs.IntVar(&o.n, "n", 3, fmt.Sprintf("number of events, sent %d per request", telemetry.MaxBatchSize))
	fs.StringVar(&o.account, "account", "acct-demo-001", "account id")
	fs.StringVar(&o.status, "status", statusMixed, "ok, error or mixed")
	fs.BoolVar(&o.dup, "dup", false, "send the same events a second time")
	fs.DurationVar(&o.ago, "ago", 0, "how long ago the events occurred, e.g. 2m")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case o.n < 1:
		return errors.New("-n must be at least 1")
	case o.ago < 0 || o.ago >= telemetry.MaxAge:
		return fmt.Errorf("-ago must be from 0 to under %s", telemetry.MaxAge)
	case o.status != telemetry.StatusOK && o.status != telemetry.StatusError && o.status != statusMixed:
		return fmt.Errorf("-status must be ok, error or mixed, not %q", o.status)
	}
	if o.token = strings.TrimSpace(getenv("INGEST_TOKEN")); o.token == "" {
		return errors.New("INGEST_TOKEN is not set")
	}
	client := &http.Client{Timeout: requestTimeout}
	return send(ctx, client, o, generate(time.Now().Add(-o.ago), o.account, o.status, o.n), out)
}

// generate returns n API call events that occurred at now. Ids are unique
// within a run and, through the timestamp, across runs. With status mixed,
// every second event is an error.
func generate(now time.Time, account, status string, n int) []telemetry.Event {
	now = now.UTC()
	events := make([]telemetry.Event, n)
	for i := range events {
		st := status
		if status == statusMixed {
			st = telemetry.StatusOK
			if i%2 == 1 {
				st = telemetry.StatusError
			}
		}
		latency := 120
		if st == telemetry.StatusError {
			latency = 2300
		}
		events[i] = telemetry.Event{
			EventID:    fmt.Sprintf("emit-%d-%d", now.UnixNano(), i),
			AccountID:  account,
			Type:       telemetry.TypeAPICall,
			Status:     st,
			LatencyMS:  &latency,
			OccurredAt: now.Format(time.RFC3339Nano),
			Endpoint:   "/v1/payments",
		}
	}
	return events
}

// send posts the events in requests of at most telemetry.MaxBatchSize, twice
// over if o.dup is set, and stops at the first request that fails.
func send(ctx context.Context, client *http.Client, o options, events []telemetry.Event, out io.Writer) error {
	passes := 1
	if o.dup {
		passes = 2
	}
	url := strings.TrimRight(o.url, "/") + "/v1/events"
	for range passes {
		for chunk := range slices.Chunk(events, telemetry.MaxBatchSize) {
			if err := post(ctx, client, url, o.token, chunk, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// post sends one request and prints its status code and response body.
func post(ctx context.Context, client *http.Client, url, token string, events []telemetry.Event, out io.Writer) error {
	body, err := json.Marshal(telemetry.Batch{Events: events})
	if err != nil {
		return fmt.Errorf("encoding events: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	reply, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if _, err := fmt.Fprintf(out, "%d %s\n", resp.StatusCode, bytes.TrimSpace(reply)); err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("request failed with status %d", resp.StatusCode)
	}
	return nil
}
