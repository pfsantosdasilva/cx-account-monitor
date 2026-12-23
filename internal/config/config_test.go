package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadAPI(t *testing.T) {
	const token = "test-ingest-token-xxxx"
	defaults := Config{
		HTTPAddr: ":8080", Region: "us-east-1", TableName: "cx-account-monitor",
		TelemetryQueueName: "cx-account-monitor-telemetry",
		ArchiveDir:         "./dist/archive",
		IngestToken:        token,
	}
	tests := []struct {
		name    string
		env     map[string]string
		want    Config
		wantErr string // substring; empty means no error
	}{
		{name: "defaults", want: defaults},
		{name: "blank values fall back to defaults", env: map[string]string{"HTTP_ADDR": "  "}, want: defaults},
		{
			name: "overrides",
			env: map[string]string{
				"HTTP_ADDR": "127.0.0.1:9000", "AWS_REGION": "eu-west-1", "TABLE_NAME": "other-table",
				"DYNAMODB_ENDPOINT": "http://localhost:8000", "SQS_ENDPOINT": "http://localhost:9324",
				"TELEMETRY_QUEUE_NAME": "q", "TELEMETRY_QUEUE_URL": "http://localhost:9324/000000000000/q",
				"ARCHIVE_BUCKET": "test-bucket", "ARCHIVE_DIR": "/tmp/archive", "S3_ENDPOINT": "http://localhost:9000",
			},
			want: Config{
				HTTPAddr: "127.0.0.1:9000", Region: "eu-west-1", TableName: "other-table",
				DynamoDBEndpoint: "http://localhost:8000", SQSEndpoint: "http://localhost:9324",
				TelemetryQueueName: "q", TelemetryQueueURL: "http://localhost:9324/000000000000/q",
				ArchiveBucket: "test-bucket", ArchiveDir: "/tmp/archive", S3Endpoint: "http://localhost:9000",
				IngestToken: token,
			},
		},
		{name: "bad address", env: map[string]string{"HTTP_ADDR": "8080"}, wantErr: "HTTP_ADDR"},
		{name: "bad region", env: map[string]string{"AWS_REGION": "nowhere"}, wantErr: "AWS_REGION"},
		{name: "bad dynamodb endpoint", env: map[string]string{"DYNAMODB_ENDPOINT": "localhost:8000"}, wantErr: "DYNAMODB_ENDPOINT"},
		{name: "bad sqs endpoint", env: map[string]string{"SQS_ENDPOINT": "ftp://x"}, wantErr: "SQS_ENDPOINT"},
		{name: "bad queue url", env: map[string]string{"TELEMETRY_QUEUE_URL": "q"}, wantErr: "TELEMETRY_QUEUE_URL"},
		{name: "bad table name", env: map[string]string{"TABLE_NAME": "a b"}, wantErr: "TABLE_NAME"},
		{name: "bad queue name", env: map[string]string{"TELEMETRY_QUEUE_NAME": "a/b"}, wantErr: "TELEMETRY_QUEUE_NAME"},
		{name: "bad bucket name", env: map[string]string{"ARCHIVE_BUCKET": "Bad_Bucket"}, wantErr: "ARCHIVE_BUCKET"},
		{name: "bucket with double dot", env: map[string]string{"ARCHIVE_BUCKET": "a..b"}, wantErr: "ARCHIVE_BUCKET"},
		{name: "bad s3 endpoint", env: map[string]string{"S3_ENDPOINT": "localhost:9000"}, wantErr: "S3_ENDPOINT"},
		{name: "missing ingest token", env: map[string]string{"INGEST_TOKEN": " "}, wantErr: "INGEST_TOKEN"},
		{name: "short ingest token", env: map[string]string{"INGEST_TOKEN": strings.Repeat("t", 15)}, wantErr: "INGEST_TOKEN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadAPI(func(k string) string {
				if v, ok := tt.env[k]; ok || k != "INGEST_TOKEN" {
					return v
				}
				return token
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.want.AnalyticsDailyCap = 500 // the default, in every case here
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLoadDoesNotNeedIngestToken(t *testing.T) {
	for _, token := range []string{"", "short", strings.Repeat("t", 32)} {
		c, err := Load(func(k string) string {
			if k == "INGEST_TOKEN" {
				return token
			}
			return ""
		})
		if err != nil {
			t.Fatalf("token %q: %v", token, err)
		}
		if c.IngestToken != "" {
			t.Fatalf("Load kept the ingest token %q", c.IngestToken)
		}
	}
}

func TestLoadAPIReportsSharedAndTokenErrors(t *testing.T) {
	_, err := LoadAPI(func(k string) string {
		if k == "AWS_REGION" {
			return "nowhere"
		}
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "AWS_REGION") || !strings.Contains(err.Error(), "INGEST_TOKEN") {
		t.Fatalf("err = %v, want both problems", err)
	}
}

func TestLoadEvaluator(t *testing.T) {
	const oneRule = `{"rules":[{"id":"quiet","type":"inactivity","threshold":5,"min_events":1,"severity":"low"}]}`
	tests := []struct {
		name     string
		env      map[string]string
		rules    int
		cooldown time.Duration
		wantErr  string // substring; empty means no error
	}{
		{name: "defaults", rules: 3, cooldown: 30 * time.Minute},
		{name: "overrides", env: map[string]string{"ALERT_RULES": oneRule, "INCIDENT_COOLDOWN": "1h"}, rules: 1, cooldown: time.Hour},
		{name: "shortest cooldown", env: map[string]string{"INCIDENT_COOLDOWN": "1m"}, rules: 3, cooldown: time.Minute},
		{name: "longest cooldown", env: map[string]string{"INCIDENT_COOLDOWN": "24h"}, rules: 3, cooldown: 24 * time.Hour},
		{name: "cooldown too short", env: map[string]string{"INCIDENT_COOLDOWN": "59s"}, wantErr: "INCIDENT_COOLDOWN"},
		{name: "cooldown too long", env: map[string]string{"INCIDENT_COOLDOWN": "24h1s"}, wantErr: "INCIDENT_COOLDOWN"},
		{name: "cooldown not a duration", env: map[string]string{"INCIDENT_COOLDOWN": "30"}, wantErr: "INCIDENT_COOLDOWN"},
		{name: "bad rules", env: map[string]string{"ALERT_RULES": `{"rules":[]}`}, wantErr: "ALERT_RULES"},
		{name: "bad shared setting", env: map[string]string{"TABLE_NAME": "a b"}, wantErr: "TABLE_NAME"},
		{name: "event bus", env: map[string]string{"EVENT_BUS_NAME": "test-bus"}, rules: 3, cooldown: 30 * time.Minute},
		{name: "bad event bus", env: map[string]string{"EVENT_BUS_NAME": "a b"}, wantErr: "EVENT_BUS_NAME"},
		{name: "bad bus queue", env: map[string]string{"BUS_OUT_QUEUE_NAME": "a.b"}, wantErr: "BUS_OUT_QUEUE_NAME"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadEvaluator(func(k string) string { return tt.env[k] })
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Rules) != tt.rules || got.Cooldown != tt.cooldown || got.TableName != "cx-account-monitor" {
				t.Fatalf("got %+v", got)
			}
			if got.EventBusName != tt.env["EVENT_BUS_NAME"] || got.BusOutQueueName != "cx-account-monitor-bus-out" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
