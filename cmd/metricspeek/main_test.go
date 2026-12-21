package main

import (
	"io"
	"strings"
	"testing"
)

func TestRunRefusesRealAWS(t *testing.T) {
	err := run(nil, func(string) string { return "" }, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "DYNAMODB_ENDPOINT") {
		t.Fatalf("err = %v, want a refusal", err)
	}
}
