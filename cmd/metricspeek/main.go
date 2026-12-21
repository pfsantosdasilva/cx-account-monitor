// Command metricspeek prints the stored metrics of one account as JSON lines,
// for local debugging. It refuses to run without DYNAMODB_ENDPOINT so it can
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
	if err := fs.Parse(args); err != nil {
		return err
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
	account, minutes, err := dynamo.NewMetrics(clients.DynamoDB, cfg.TableName).Account(ctx, *accountID)
	if err != nil {
		return err
	}
	return write(out, account, minutes)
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
