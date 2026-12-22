// Command worker records telemetry events from SQS: a Lambda behind an event
// source mapping in AWS, a long-polling loop against ElasticMQ locally.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/archive"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/awsx"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/config"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/version"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/worker"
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
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	inLambda := os.Getenv("AWS_LAMBDA_FUNCTION_NAME") != ""
	var archiver archive.Archiver = &archive.Dir{Root: cfg.ArchiveDir}
	switch {
	case cfg.ArchiveBucket != "":
		archiver = &archive.S3{Client: clients.S3, Bucket: cfg.ArchiveBucket}
	case inLambda:
		// A Lambda's disk does not last: fail the deploy, not every batch.
		return errors.New("ARCHIVE_BUCKET is required on Lambda")
	}
	h := &worker.Handler{Recorder: dynamo.NewMetrics(clients.DynamoDB, cfg.TableName), Archiver: archiver, Logger: logger}

	if inLambda {
		logger.Info("starting lambda", "version", version.Version)
		lambda.StartWithOptions(h.Handle, lambda.WithContext(ctx))
		return nil
	}

	queueURL := cfg.TelemetryQueueURL
	if queueURL == "" {
		lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := clients.SQS.GetQueueUrl(lookupCtx, &sqs.GetQueueUrlInput{QueueName: aws.String(cfg.TelemetryQueueName)})
		if err != nil {
			return fmt.Errorf("sqs get queue url: %w", err)
		}
		queueURL = aws.ToString(out.QueueUrl)
	}
	logger.Info("polling queue", "queue", cfg.TelemetryQueueName, "version", version.Version)
	(&worker.Poller{Client: clients.SQS, QueueURL: queueURL, Handler: h, Logger: logger}).Run(ctx)
	logger.Info("stopped")
	return nil
}
