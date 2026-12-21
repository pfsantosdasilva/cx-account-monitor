//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/httpapi"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
)

// Requires `docker compose up -d --wait`.
func TestReadyzAgainstCompose(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	base, err := config.Load(func(k string) string {
		return map[string]string{
			"DYNAMODB_ENDPOINT": "http://localhost:8000",
			"SQS_ENDPOINT":      "http://localhost:9324",
			"INGEST_TOKEN":      "test-ingest-token-xxxx",
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	setup, err := awsx.NewClients(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	// Twice: local setup must be idempotent.
	for range 2 {
		if err := dynamo.EnsureTable(ctx, setup.DynamoDB, base.TableName); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name   string
		mutate func(*config.Config)
		want   int
	}{
		{name: "all up", want: http.StatusOK},
		{name: "missing table", mutate: func(c *config.Config) { c.TableName = "does-not-exist" }, want: http.StatusServiceUnavailable},
		{name: "missing queue", mutate: func(c *config.Config) { c.TelemetryQueueName = "does-not-exist" }, want: http.StatusServiceUnavailable},
		{name: "dynamodb unreachable", mutate: func(c *config.Config) { c.DynamoDBEndpoint = "http://localhost:1" }, want: http.StatusServiceUnavailable},
		{name: "sqs unreachable", mutate: func(c *config.Config) { c.SQSEndpoint = "http://localhost:1" }, want: http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			clients, err := awsx.NewClients(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			h := httpapi.New(httpapi.Options{Checkers: []httpapi.Checker{
				awsx.DynamoDBChecker{Client: clients.DynamoDB, TableName: cfg.TableName},
				awsx.SQSChecker{Client: clients.SQS, QueueName: cfg.TelemetryQueueName},
			}})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
			if rec.Code != tt.want {
				t.Fatalf("status %d, want %d", rec.Code, tt.want)
			}
		})
	}
}
