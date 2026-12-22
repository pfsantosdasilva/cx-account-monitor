// Command evaluator opens and resolves incidents from the account metrics and
// announces the opened ones: a Lambda on a schedule in AWS, a once-a-minute loop
// locally.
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
	"github.com/pfsantosdasilva/cx-account-monitor/internal/bus"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/incidents"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
)

const (
	interval = time.Minute
	// The two parts of a run have their own time, so that a slow evaluation
	// cannot keep events from going out. Together they end before the next run.
	evaluateTimeout = 40 * time.Second
	flushTimeout    = 10 * time.Second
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
	inLambda := getenv("AWS_LAMBDA_FUNCTION_NAME") != ""
	if inLambda && cfg.EventBusName == "" {
		// Fail the deploy: there is no local queue to stand in for the bus.
		return errors.New("EVENT_BUS_NAME is required on Lambda")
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
	var publisher bus.Publisher = &bus.LocalQueue{Client: clients.SQS, QueueName: cfg.BusOutQueueName, Region: cfg.Region}
	if cfg.EventBusName != "" {
		publisher = &bus.EventBridge{Client: clients.EventBridge, BusName: cfg.EventBusName}
	}
	relay := &bus.Relay{Outbox: dynamo.NewOutbox(clients.DynamoDB, cfg.TableName), Publisher: publisher, Logger: logger}
	evaluate := cycle(func(ctx context.Context) error {
		_, err := evaluator.Run(ctx)
		return err
	}, relay.Flush)

	switch {
	case inLambda:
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

// cycle is one run: evaluate, then flush the outbox, also when the evaluation
// failed. There is no separate sweeper: every run flushes what earlier ones left
// behind, so an event missed by a crash or a bus outage goes out a run later.
func cycle(evaluate, flush func(context.Context) error) func(context.Context) error {
	step := func(ctx context.Context, timeout time.Duration, f func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return f(ctx)
	}
	return func(ctx context.Context) error {
		evaluated := step(ctx, evaluateTimeout, evaluate)
		return errors.Join(evaluated, step(ctx, flushTimeout, flush))
	}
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
