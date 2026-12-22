package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

func TestRunRefusesRealAWS(t *testing.T) {
	err := run(nil, func(string) string { return "" }, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "DYNAMODB_ENDPOINT") {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

func TestRunRejectsBadFlags(t *testing.T) {
	for _, args := range [][]string{{"-window", "-1m"}, {"-window", "5m", "-accounts"}} {
		if err := run(args, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "-window") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestRunRejectsBadTopErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-top-errors", "7"}, {"-top-errors", "0d"}, {"-top-errors", "xd"}, {"-top-errors", "32d"},
		{"-top-errors", "7d", "-accounts"}, {"-top-errors", "7d", "-window", "5m"},
	} {
		if err := run(args, func(string) string { return "" }, io.Discard); err == nil || !strings.Contains(err.Error(), "-top-errors") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestWriteRanking(t *testing.T) {
	var out strings.Builder
	if err := writeRanking(&out, []metrics.AccountErrors{{AccountID: "acct-test", Errors: 2, Total: 5}}); err != nil {
		t.Fatal(err)
	}
	want := `{"kind":"top_errors","rank":1,"account_id":"acct-test","errors":2,"total":5}`
	if got := strings.TrimSpace(out.String()); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestWriteWindow(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	latency := make([]int, len(metrics.LatencyBoundsMS))
	latency[3] = 2
	tests := []struct {
		name    string
		account metrics.Account
		window  metrics.Window
		want    string
	}{
		{
			"with events", metrics.Account{AccountID: "acct-test", LastSeenAt: now.Add(-90 * time.Second)},
			metrics.Window{Total: 2, Errors: 1, ErrorRate: 0.5, Latency: latency},
			`{"kind":"window","account_id":"acct-test","window":"5m0s","total":2,"errors":1,"error_rate":0.5,"p95_ms":200,"inactivity":"1m30s"}`,
		},
		{
			"unknown account", metrics.Account{AccountID: "acct-test"}, metrics.Window{},
			`{"kind":"window","account_id":"acct-test","window":"5m0s","total":0,"errors":0,"error_rate":0,"p95_ms":null,"inactivity":null}`,
		},
	}
	for _, tt := range tests {
		var out strings.Builder
		if err := writeWindow(&out, tt.account, tt.window, 5*time.Minute, now); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(out.String()); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}
