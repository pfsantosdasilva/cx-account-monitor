package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Dir archives to files under Root with the same keys as S3, for local runs.
type Dir struct {
	Root string
	Now  func() time.Time // defaults to time.Now
}

var _ Archiver = (*Dir)(nil)

// Write implements Archiver. The file appears complete or not at all.
func (a *Dir) Write(ctx context.Context, events []telemetry.Event) error {
	if len(events) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	body, err := encode(events)
	if err != nil {
		return err
	}
	path := filepath.Join(a.Root, filepath.FromSlash(objectKey(a.Now)))
	if err := writeFile(path, body); err != nil {
		return fmt.Errorf("archive file: %w", err)
	}
	return nil
}

// writeFile writes to a temporary file next to path and renames it.
func writeFile(path string, body []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if err == nil {
			return
		}
		if !closed {
			err = errors.Join(err, f.Close())
		}
		err = errors.Join(err, os.Remove(f.Name()))
	}()
	if _, err := f.Write(body); err != nil {
		return err
	}
	if err := f.Chmod(0o640); err != nil {
		return err
	}
	closed = true
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
