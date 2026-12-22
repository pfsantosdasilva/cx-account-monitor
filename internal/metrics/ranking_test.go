package metrics

import (
	"fmt"
	"slices"
	"testing"
)

func TestRankByErrors(t *testing.T) {
	entry := func(id string, errs, total int) AccountErrors {
		return AccountErrors{AccountID: id, Errors: errs, Total: total}
	}
	tests := []struct {
		name  string
		in    []AccountErrors
		limit int
		want  []AccountErrors
	}{
		{name: "empty", limit: 5, want: []AccountErrors{}},
		{
			name: "sums days and sorts", limit: 5,
			in:   []AccountErrors{entry("a", 1, 2), entry("b", 2, 2), entry("a", 3, 4)},
			want: []AccountErrors{entry("a", 4, 6), entry("b", 2, 2)},
		},
		{
			name: "ties by account id", limit: 5,
			in:   []AccountErrors{entry("c", 1, 1), entry("a", 0, 9), entry("b", 1, 7)},
			want: []AccountErrors{entry("b", 1, 7), entry("c", 1, 1), entry("a", 0, 9)},
		},
		{
			name: "limit", limit: 1,
			in:   []AccountErrors{entry("a", 1, 1), entry("b", 2, 2)},
			want: []AccountErrors{entry("b", 2, 2)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RankByErrors(tt.in, tt.limit); !slices.Equal(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRankByErrorsCap(t *testing.T) {
	var in []AccountErrors
	for i := range MaxRanked + 5 {
		in = append(in, AccountErrors{AccountID: fmt.Sprintf("acct-%03d", i), Total: 1})
	}
	for _, limit := range []int{-1, 0, MaxRanked + 1} {
		if got := len(RankByErrors(in, limit)); got != MaxRanked {
			t.Errorf("limit %d: %d accounts, want %d", limit, got, MaxRanked)
		}
	}
}
