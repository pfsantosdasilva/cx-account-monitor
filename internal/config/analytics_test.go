package config

import (
	"strings"
	"testing"
)

func TestAnalyticsDailyCap(t *testing.T) {
	tests := []struct {
		value string
		want  int
		ok    bool
	}{
		{"", 500, true}, {"1", 1, true}, {"5000", 5000, true},
		{"0", 0, false}, {"5001", 0, false}, {"many", 0, false},
	}
	for _, tt := range tests {
		env := map[string]string{"INGEST_TOKEN": strings.Repeat("x", 32), "ANALYTICS_DAILY_CAP": tt.value}
		c, err := LoadAPI(func(k string) string { return env[k] })
		if (err == nil) != tt.ok || (tt.ok && c.AnalyticsDailyCap != tt.want) {
			t.Errorf("%q: cap %d, err %v", tt.value, c.AnalyticsDailyCap, err)
		}
	}
}
