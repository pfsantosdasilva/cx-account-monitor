package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestRun(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		status  int
		wantErr bool
	}{
		{name: "once", args: []string{"-once"}, status: http.StatusOK},
		{name: "once failing", args: []string{"-once"}, status: http.StatusBadRequest, wantErr: true},
		{name: "unknown flag", args: []string{"-nope"}, wantErr: true},
		{name: "extra argument", args: []string{"-once", "more"}, wantErr: true},
		{name: "bad cooldown", args: []string{"-once"}, env: map[string]string{"INCIDENT_COOLDOWN": "1s"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Stands in for DynamoDB: a table without accounts.
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/x-amz-json-1.0")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, `{"Items":[]}`)
			}))
			defer srv.Close()
			env := map[string]string{"DYNAMODB_ENDPOINT": srv.URL}
			for k, v := range tt.env {
				env[k] = v
			}
			err := run(t.Context(), tt.args, func(k string) string { return env[k] }, discard)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runs, running := 0, false
	loop(ctx, time.Millisecond, func(context.Context) error {
		if running {
			t.Error("runs overlap")
		}
		running = true
		defer func() { running = false }()
		time.Sleep(3 * time.Millisecond) // longer than the interval
		if runs++; runs == 3 {
			cancel()
		}
		return errors.New("boom")
	}, discard)
	if runs != 3 {
		t.Fatalf("%d runs, want 3: a failure must not end the loop, cancellation must", runs)
	}
}

func TestCycle(t *testing.T) {
	evaluationErr, flushErr := errors.New("evaluation"), errors.New("flush")
	tests := []struct {
		name     string
		evaluate func(context.Context) error
		want     error
	}{
		{name: "evaluated", evaluate: func(context.Context) error { return nil }},
		{name: "failed", evaluate: func(context.Context) error { return evaluationErr }, want: evaluationErr},
		{name: "timed out", evaluate: func(context.Context) error { return context.DeadlineExceeded }, want: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flushed := false
			err := cycle(tt.evaluate, func(ctx context.Context) error {
				flushed = true
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > flushTimeout || ctx.Err() != nil {
					t.Errorf("flush context: deadline %v, err %v", deadline, ctx.Err())
				}
				return flushErr
			})(t.Context())
			if !flushed || !errors.Is(err, flushErr) || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("flushed = %v, err = %v", flushed, err)
			}
		})
	}
}

func TestLambdaNeedsEventBus(t *testing.T) {
	getenv := func(k string) string {
		if k == "AWS_LAMBDA_FUNCTION_NAME" {
			return "test-function"
		}
		return ""
	}
	err := run(t.Context(), nil, getenv, discard)
	if err == nil || !strings.Contains(err.Error(), "EVENT_BUS_NAME") {
		t.Fatalf("err = %v", err)
	}
}
