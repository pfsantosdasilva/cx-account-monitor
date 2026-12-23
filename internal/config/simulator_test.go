package config

import (
	"strings"
	"testing"
)

func TestLoadSimulator(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		limit   int
		wantErr string // substring; empty means no error
	}{
		{name: "defaults, no ingest token", limit: 3000},
		{name: "lowest", env: map[string]string{"SIM_DAILY_CAP": "1"}, limit: 1},
		{name: "highest", env: map[string]string{"SIM_DAILY_CAP": "10000"}, limit: 10000},
		{name: "zero", env: map[string]string{"SIM_DAILY_CAP": "0"}, wantErr: "SIM_DAILY_CAP"},
		{name: "too high", env: map[string]string{"SIM_DAILY_CAP": "10001"}, wantErr: "SIM_DAILY_CAP"},
		{name: "not a number", env: map[string]string{"SIM_DAILY_CAP": "many"}, wantErr: "SIM_DAILY_CAP"},
		{name: "bad shared setting", env: map[string]string{"TABLE_NAME": "a b"}, wantErr: "TABLE_NAME"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadSimulator(func(k string) string { return tt.env[k] })
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %s", err, tt.wantErr)
				}
				return
			}
			if err != nil || got.DailyCap != tt.limit {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
