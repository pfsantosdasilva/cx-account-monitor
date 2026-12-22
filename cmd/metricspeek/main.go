// Command metricspeek prints the stored metrics of one account, a window of
// them (-window), the known accounts (-accounts) or the accounts with the most
// errors (-top-errors) as JSON lines, for local debugging. It refuses to run without DYNAMODB_ENDPOINT so it can
// never read real AWS.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
)

func main() {
	err := run(os.Args[1:], os.Getenv, os.Stdout)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "metricspeek:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet("metricspeek", flag.ContinueOnError)
	accountID := fs.String("account", "acct-demo-001", "account id")
	window := fs.Duration("window", 0, "print the metrics of the last `duration` (e.g. 5m) instead of every minute")
	accounts := fs.Bool("accounts", false, "list the known accounts")
	topErrors := fs.String("top-errors", "", "rank the accounts by errors over the last `days` UTC days, today included (e.g. 7d)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var days int
	if *topErrors != "" {
		var err error
		if days, err = parseDays(*topErrors); err != nil {
			return err
		}
		if *window != 0 || *accounts {
			return errors.New("-top-errors cannot be used with -window or -accounts")
		}
	}
	switch {
	case *window < 0:
		return errors.New("-window must be positive")
	case *window > 0 && *accounts:
		return errors.New("-window and -accounts cannot be used together")
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	if cfg.DynamoDBEndpoint == "" {
		return errors.New("DYNAMODB_ENDPOINT is empty: refusing to run against real AWS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	store := dynamo.NewMetrics(clients.DynamoDB, cfg.TableName)
	switch {
	case days > 0:
		now := time.Now().UTC()
		ranking, err := store.TopErrors(ctx, now.AddDate(0, 0, 1-days), now, topLimit)
		if err != nil {
			return err
		}
		return writeRanking(out, ranking)
	case *accounts:
		ids, err := store.ListAccounts(ctx)
		if err != nil {
			return err
		}
		return writeAccounts(out, ids)
	case *window > 0:
		now := time.Now().UTC()
		summary, err := store.Summary(ctx, *accountID)
		if err != nil {
			return err
		}
		w, err := store.Window(ctx, *accountID, now.Add(-*window), now)
		if err != nil {
			return err
		}
		return writeWindow(out, summary, w, *window, now)
	}
	account, minutes, err := store.Account(ctx, *accountID)
	if err != nil {
		return err
	}
	return write(out, account, minutes)
}

// topLimit is how many accounts -top-errors prints.
const topLimit = 10

// parseDays reads a number of days written as "7d".
func parseDays(s string) (int, error) {
	number, found := strings.CutSuffix(s, "d")
	n, err := strconv.Atoi(number)
	if !found || err != nil || n < 1 || n > 31 {
		return 0, fmt.Errorf("-top-errors %q: want a number of days from 1d to 31d", s)
	}
	return n, nil
}

// writeRanking prints one line per account, worst first.
func writeRanking(out io.Writer, ranking []metrics.AccountErrors) error {
	enc := json.NewEncoder(out)
	for i, a := range ranking {
		if err := enc.Encode(struct {
			Kind string `json:"kind"`
			Rank int    `json:"rank"`
			metrics.AccountErrors
		}{"top_errors", i + 1, a}); err != nil {
			return err
		}
	}
	return nil
}

// write prints one line for the account and one per minute.
func write(out io.Writer, account metrics.Account, minutes []metrics.Minute) error {
	enc := json.NewEncoder(out)
	if err := enc.Encode(struct {
		Kind string `json:"kind"`
		metrics.Account
	}{"meta", account}); err != nil {
		return err
	}
	for _, m := range minutes {
		if err := enc.Encode(struct {
			Kind string `json:"kind"`
			metrics.Minute
		}{"minute", m}); err != nil {
			return err
		}
	}
	return nil
}

// writeAccounts prints one line per account.
func writeAccounts(out io.Writer, ids []string) error {
	enc := json.NewEncoder(out)
	for _, id := range ids {
		if err := enc.Encode(struct {
			Kind      string `json:"kind"`
			AccountID string `json:"account_id"`
		}{"account", id}); err != nil {
			return err
		}
	}
	return nil
}

// writeWindow prints one line. p95_ms is null without latencies and inactivity
// is null for an account never seen.
func writeWindow(out io.Writer, account metrics.Account, w metrics.Window, length time.Duration, now time.Time) error {
	line := struct {
		Kind       string  `json:"kind"`
		AccountID  string  `json:"account_id"`
		Window     string  `json:"window"`
		Total      int     `json:"total"`
		Errors     int     `json:"errors"`
		ErrorRate  float64 `json:"error_rate"`
		P95MS      *int    `json:"p95_ms"`
		Inactivity *string `json:"inactivity"`
	}{Kind: "window", AccountID: account.AccountID, Window: length.String(), Total: w.Total, Errors: w.Errors, ErrorRate: w.ErrorRate}
	if ms, ok := metrics.P95(w.Latency); ok {
		line.P95MS = &ms
	}
	if idle, ok := metrics.Inactivity(account.LastSeenAt, now); ok {
		text := idle.Round(time.Second).String()
		line.Inactivity = &text
	}
	return json.NewEncoder(out).Encode(line)
}
