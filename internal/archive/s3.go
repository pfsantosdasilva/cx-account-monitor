package archive

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// PutObjectAPI is the subset of *s3.Client used by S3.
type PutObjectAPI interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// S3 archives to a bucket. The caller bounds Write with the context.
type S3 struct {
	Client PutObjectAPI
	Bucket string
	Now    func() time.Time // defaults to time.Now
}

var _ Archiver = (*S3)(nil)

// Write implements Archiver.
func (a *S3) Write(ctx context.Context, events []telemetry.Event) error {
	if len(events) == 0 {
		return nil
	}
	body, err := encode(events)
	if err != nil {
		return err
	}
	if _, err := a.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:          aws.String(a.Bucket),
		Key:             aws.String(objectKey(a.Now)),
		Body:            bytes.NewReader(body),
		ContentType:     aws.String("application/x-ndjson"),
		ContentEncoding: aws.String("gzip"),
	}); err != nil {
		return fmt.Errorf("s3 put object: %w", err)
	}
	return nil
}
