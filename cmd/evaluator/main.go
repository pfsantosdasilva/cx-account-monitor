// Command evaluator opens and resolves incidents from the account metrics: a
// Lambda on a schedule in AWS, a once-a-minute loop locally.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
)

const (
	interval = time.Minute
	// runTimeout ends a run before the next one is due.
	runTimeout = 50 * time.Second
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, logger)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		logger.Error("fatal", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("evaluator", flag.ContinueOnError)
	once := fs.Bool("once", false, "evaluate once and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	cfg, err := config.LoadEvaluator(getenv)
	if err != nil {
		return err
	}
	clients, err := awsx.NewClients(ctx, cfg.Config)
	if err != nil {
		return err
	}
	evaluator := &incidents.Evaluator{
		Rules:    cfg.Rules,
		Cooldown: cfg.Cooldown,
		Metrics:  dynamo.NewMetrics(clients.DynamoDB, cfg.TableName),
		Store:    dynamo.NewIncidents(clients.DynamoDB, cfg.TableName),
		Logger:   logger,
		Now:      time.Now,
	}
	evaluate := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, runTimeout)
		defer cancel()
		_, err := evaluator.Run(ctx)
		return err
	}

	switch {
	case getenv("AWS_LAMBDA_FUNCTION_NAME") != "":
		logger.Info("starting lambda", "version", version.Version)
		// The schedule's payload says nothing the evaluator needs.
		lambda.StartWithOptions(func(ctx context.Context, _ json.RawMessage) error {
			return evaluate(ctx)
		}, lambda.WithContext(ctx))
		return nil
	case *once:
		return evaluate(ctx)
	}
	logger.Info("evaluating", "interval", interval.String(), "version", version.Version)
	loop(ctx, interval, evaluate, logger)
	logger.Info("stopped")
	return nil
}

// loop evaluates now and then every interval, until ctx is done. Runs do not
// overlap, and a failed one is only logged.
func loop(ctx context.Context, every time.Duration, evaluate func(context.Context) error, logger *slog.Logger) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := evaluate(ctx); err != nil && ctx.Err() == nil {
			logger.Error("evaluation failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
