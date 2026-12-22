package metrics

import (
	"cmp"
	"slices"
)

// MaxRanked is the most accounts a ranking returns.
const MaxRanked = 100

// AccountErrors is what one account did over a range of days.
type AccountErrors struct {
	AccountID string `json:"account_id"`
	Errors    int    `json:"errors"`
	Total     int    `json:"total"`
}

// RankByErrors adds up the entries of each account (e.g. one per day) and
// returns the accounts with the most errors first, ties in account id order.
// At most limit are returned; a limit below 1 or above MaxRanked means
// MaxRanked. The input is not changed.
func RankByErrors(entries []AccountErrors, limit int) []AccountErrors {
	if limit < 1 || limit > MaxRanked {
		limit = MaxRanked
	}
	sums := make(map[string]AccountErrors, len(entries))
	for _, e := range entries {
		sum := sums[e.AccountID]
		sum.AccountID = e.AccountID
		sum.Errors += e.Errors
		sum.Total += e.Total
		sums[e.AccountID] = sum
	}
	ranked := make([]AccountErrors, 0, len(sums))
	for _, sum := range sums {
		ranked = append(ranked, sum)
	}
	slices.SortFunc(ranked, func(a, b AccountErrors) int {
		return cmp.Or(cmp.Compare(b.Errors, a.Errors), cmp.Compare(a.AccountID, b.AccountID))
	})
	return ranked[:min(limit, len(ranked))]
}
