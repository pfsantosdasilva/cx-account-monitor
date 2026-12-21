package metrics

import (
	"testing"
	"time"
)

func TestBucketIndex(t *testing.T) {
	tests := []struct{ ms, want int }{
		{0, 0}, {25, 0}, {26, 1}, {50, 1}, {100, 2}, {101, 3}, {200, 3}, {300, 4}, {500, 5},
		{750, 6}, {1000, 7}, {2000, 8}, {5000, 9}, {10000, 10}, {10001, 11}, {600_000, 11},
	}
	for _, tt := range tests {
		if got := BucketIndex(tt.ms); got != tt.want {
			t.Errorf("BucketIndex(%d) = %d, want %d", tt.ms, got, tt.want)
		}
	}
	if len(LatencyBoundsMS) != 12 {
		t.Fatalf("%d buckets, want 12", len(LatencyBoundsMS))
	}
}

func TestMinuteKey(t *testing.T) {
	at := time.Date(2026, 1, 2, 1, 4, 59, 999, time.FixedZone("plus2", 2*60*60))
	if got, want := MinuteKey(at), "2026-01-01T23:04"; got != want {
		t.Fatalf("MinuteKey = %q, want %q", got, want)
	}
}
