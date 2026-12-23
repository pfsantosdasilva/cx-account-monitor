// Command simschedule sends the demo traffic of the last 5 minutes to the
// telemetry queue, within a daily cap: a Lambda on a schedule in AWS, a single
// run with -once locally.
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
	"github.com/pfsantosdasilva/cx-account-monitor/internal/queue"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/simulator"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
)

const runTimeout = 25 * time.Second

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
	fs := flag.NewFlagSet("simschedule", flag.ContinueOnError)
	once := fs.Bool("once", false, "send the last slot once and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	inLambda := getenv("AWS_LAMBDA_FUNCTION_NAME") != ""
	if !inLambda && !*once {
		return errors.New("outside Lambda only -once is supported")
	}
	cfg, err := config.LoadSimulator(getenv)
	if err != nil {
		return err
	}
	clients, err := awsx.NewClients(ctx, cfg.Config)
	if err != nil {
		return err
	}
	s := &scheduled{
		budget:    dynamo.NewBudget(clients.DynamoDB, cfg.TableName),
		publisher: queue.NewSQS(clients.SQS, cfg.TelemetryQueueName, cfg.TelemetryQueueURL),
		limit:     cfg.DailyCap,
		now:       time.Now,
		logger:    logger,
	}
	if !inLambda {
		return s.run(ctx)
	}
	logger.Info("starting lambda", "version", version.Version)
	// The schedule's payload says nothing the simulator needs.
	lambda.StartWithOptions(func(ctx context.Context, _ json.RawMessage) error {
		return s.run(ctx)
	}, lambda.WithContext(ctx))
	return nil
}

type budget interface {
	Reserve(ctx context.Context, at time.Time, n, limit int) (bool, error)
}

type scheduled struct {
	budget    budget
	publisher queue.Publisher
	limit     int
	now       func() time.Time
	logger    *slog.Logger
}

// run sends one slot. The budget is reserved before sending, and never given
// back: a retry after a failed publish reserves again, so the day may send less
// than the cap but never more.
func (s *scheduled) run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	now := s.now()
	slot := simulator.LastSlot(now)
	events := simulator.DemoSlot(slot)
	log := s.logger.With("slot", slot.Format(time.RFC3339), "events", len(events))

	ok, err := s.budget.Reserve(ctx, now, len(events), s.limit)
	if err != nil {
		log.Error("simulator run", "outcome", "reserve_failed", "error", err.Error())
		return fmt.Errorf("reserving budget: %w", err)
	}
	if !ok {
		// Not an error: a retry could not succeed today.
		log.Warn("simulator run", "outcome", "over_cap", "daily_cap", s.limit)
		return nil
	}
	if err := s.publisher.Publish(ctx, events); err != nil {
		log.Error("simulator run", "outcome", "publish_failed", "error", err.Error())
		return fmt.Errorf("publishing: %w", err)
	}
	log.Info("simulator run", "outcome", "sent")
	return nil
}
