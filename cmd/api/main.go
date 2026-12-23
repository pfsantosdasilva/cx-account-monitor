// Command api runs the HTTP API as a Lambda (API Gateway HTTP API) or as a local server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/analytics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/httpapi"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/lambdahttp"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/queue"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/readmodel"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/web"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("fatal", "error", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.LoadAPI(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	handler := httpapi.SecurityHeaders(httpapi.New(httpapi.Options{
		Checkers: []httpapi.Checker{
			awsx.DynamoDBChecker{Client: clients.DynamoDB, TableName: cfg.TableName},
			awsx.SQSChecker{Client: clients.SQS, QueueName: cfg.TelemetryQueueName, QueueURL: cfg.TelemetryQueueURL},
		},
		Logger:      logger,
		Publisher:   queue.NewSQS(clients.SQS, cfg.TelemetryQueueName, cfg.TelemetryQueueURL),
		IngestToken: cfg.IngestToken,
		ReadModel: readmodel.New(dynamo.NewMetrics(clients.DynamoDB, cfg.TableName),
			dynamo.NewIncidents(clients.DynamoDB, cfg.TableName), logger),
		Analytics: analytics.New(dynamo.NewMetrics(clients.DynamoDB, cfg.TableName),
			dynamo.NewAnalyticsBudget(clients.DynamoDB, cfg.TableName), cfg.AnalyticsDailyCap, logger),
		Web: web.Handler(),
	}))

	if os.Getenv("AWS_LAMBDA_FUNCTION_NAME") != "" {
		logger.Info("starting lambda", "version", version.Version)
		lambda.StartWithOptions(lambdahttp.Handler(handler), lambda.WithContext(ctx))
		return nil
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.HTTPAddr, "version", version.Version)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
