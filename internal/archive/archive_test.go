package archive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

var keyPattern = regexp.MustCompile(`^raw/dt=2026-01-02/hour=03/\d+-[0-9a-f]{8}\.jsonl\.gz$`)

// testNow is 03:04 UTC, given in another zone: partitions are UTC.
func testNow() time.Time {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).In(time.FixedZone("test", -5*3600))
}

func testEvents() []telemetry.Event {
	latency := 0
	return []telemetry.Event{
		{EventID: "tel-test-1", AccountID: "acct-test", Type: telemetry.TypeAPICall, Status: telemetry.StatusError, LatencyMS: &latency, OccurredAt: "2026-01-02T03:00:00Z", Endpoint: "/v1/test\nline"},
		{EventID: "tel-test-2", AccountID: "acct-test", Type: telemetry.TypeLogin, Status: telemetry.StatusOK, OccurredAt: "2026-01-02T03:00:01Z"},
	}
}

func decode(t *testing.T, r io.Reader) []telemetry.Event {
	t.Helper()
	zr, err := gzip.NewReader(r)
	if err != nil {
		t.Fatal(err)
	}
	var events []telemetry.Event
	lines := bufio.NewScanner(zr)
	for lines.Scan() {
		var e telemetry.Event
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			t.Fatalf("line %q: %v", lines.Text(), err)
		}
		events = append(events, e)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func files(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(root, path)
		names = append(names, filepath.ToSlash(name))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestDirWrite(t *testing.T) {
	root := t.TempDir()
	a := &Dir{Root: root, Now: testNow}
	for range 2 {
		if err := a.Write(t.Context(), testEvents()); err != nil {
			t.Fatal(err)
		}
	}
	names := files(t, root)
	if len(names) != 2 { // distinct keys, no temporary file left
		t.Fatalf("files = %v", names)
	}
	for _, name := range names {
		if !keyPattern.MatchString(name) {
			t.Errorf("key = %q", name)
		}
	}
	path := filepath.Join(root, names[0])
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Errorf("mode = %o", mode)
	}
	body, err := os.ReadFile(path) //nolint:gosec // a path of the test's own directory
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, bytes.NewReader(body)); !reflect.DeepEqual(got, testEvents()) {
		t.Fatalf("events = %+v", got)
	}
}

func TestDirWriteNothingAndErrors(t *testing.T) {
	root := t.TempDir()
	if err := (&Dir{Root: root}).Write(t.Context(), nil); err != nil || len(files(t, root)) != 0 {
		t.Fatalf("no events: err = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (&Dir{Root: root}).Write(cancelled, testEvents()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	notADir := filepath.Join(root, "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&Dir{Root: notADir}).Write(t.Context(), testEvents()); err == nil {
		t.Fatal("want an error when the root is a file")
	}
}

type fakeS3 struct {
	err  error
	puts []*s3.PutObjectInput
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.puts = append(f.puts, in)
	return &s3.PutObjectOutput{}, f.err
}

func TestS3Write(t *testing.T) {
	client := &fakeS3{}
	a := &S3{Client: client, Bucket: "test-bucket", Now: testNow}
	if err := a.Write(t.Context(), nil); err != nil || len(client.puts) != 0 {
		t.Fatalf("no events: err = %v, puts = %d", err, len(client.puts))
	}
	if err := a.Write(t.Context(), testEvents()); err != nil {
		t.Fatal(err)
	}
	in := client.puts[0]
	if aws.ToString(in.Bucket) != "test-bucket" || !keyPattern.MatchString(aws.ToString(in.Key)) ||
		aws.ToString(in.ContentType) != "application/x-ndjson" || aws.ToString(in.ContentEncoding) != "gzip" {
		t.Fatalf("input = %+v", in)
	}
	if got := decode(t, in.Body); !reflect.DeepEqual(got, testEvents()) {
		t.Fatalf("events = %+v", got)
	}

	client.err = errors.New("boom")
	if err := a.Write(t.Context(), testEvents()); !errors.Is(err, client.err) {
		t.Fatalf("err = %v", err)
	}
}
