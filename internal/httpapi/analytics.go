package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/analytics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
)

// Analytics ranks the accounts over a validated range of days.
type Analytics interface {
	TopErrors(ctx context.Context, r analytics.Range) (*analytics.Result, error)
}

// getTopErrors needs no token: the data is synthetic and public.
func (a *api) getTopErrors(w http.ResponseWriter, r *http.Request) {
	days, err := analytics.ParseRange(r.URL.RawQuery, a.opts.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := a.opts.Analytics.TopErrors(r.Context(), days)
	switch {
	case errors.Is(err, analytics.ErrLimitReached):
		now := a.opts.Now().UTC()
		midnight := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
		seconds := max(1, int64((midnight.Sub(now)+time.Second-1)/time.Second))
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeError(w, http.StatusTooManyRequests, "daily_limit_reached", "The daily query limit is reached")
	case err != nil:
		w.Header().Set("Retry-After", retryAfterSeconds)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "retry later")
	default:
		writeJSON(w, http.StatusOK, struct {
			GeneratedAt time.Time               `json:"generated_at"`
			From        string                  `json:"from"`
			To          string                  `json:"to"`
			Accounts    []metrics.AccountErrors `json:"accounts"`
		}{result.GeneratedAt, days.From.Format(time.DateOnly), days.To.Format(time.DateOnly), result.Accounts})
	}
}
