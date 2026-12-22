// Package archive stores the raw telemetry events, for questions the metrics
// were not built to answer. An object is gzipped JSON Lines, one event per line,
// under Hive-style date and hour partitions of the processing time (UTC).
//
// The archive is at-least-once: a redelivered event is written again, so its
// readers must dedupe by event_id.
package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/telemetry"
)

// Archiver stores events.
type Archiver interface {
	// Write stores the events as one object. No events means no object. After
	// an error the events must be written again.
	Write(ctx context.Context, events []telemetry.Event) error
}

// encode returns the events as gzipped JSON Lines.
func encode(events []telemetry.Event) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw) // ends every value with a newline
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			return nil, fmt.Errorf("encode event: %w", err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("compress events: %w", err)
	}
	return buf.Bytes(), nil
}

// objectKey names a new object written at the time given by now, or time.Now.
// The random suffix keeps concurrent writers apart.
func objectKey(now func() time.Time) string {
	if now == nil {
		now = time.Now
	}
	at := now().UTC()
	var suffix [4]byte
	_, _ = rand.Read(suffix[:]) // never fails
	return fmt.Sprintf("raw/dt=%s/hour=%s/%d-%s.jsonl.gz",
		at.Format("2006-01-02"), at.Format("15"), at.UnixNano(), hex.EncodeToString(suffix[:]))
}
