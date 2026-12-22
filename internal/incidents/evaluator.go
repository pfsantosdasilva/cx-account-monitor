package incidents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/metrics"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

// Metrics is what the evaluator reads about the accounts.
type Metrics interface {
	ListAccounts(ctx context.Context) ([]string, error)
	Summary(ctx context.Context, accountID string) (metrics.Account, error)
	// Minutes returns the minutes of an account that start in [from, to).
	Minutes(ctx context.Context, accountID string, from, to time.Time) ([]metrics.Minute, error)
}

// Store keeps the incidents. Every write is conditional: changed is false, with
// no error, when another run got there first.
type Store interface {
	Incidents(ctx context.Context, accountID string) ([]Incident, error)
	// Open writes i if the account has no incident of the rule that, at
	// i.OpenedAt, is open or cooling down.
	Open(ctx context.Context, i Incident) (changed bool, err error)
	// Resolve applies the status and times of i if incident i.ID is still open.
	Resolve(ctx context.Context, i Incident) (changed bool, err error)
	// Extend moves the expiry to i.ExpiresAt if incident i.ID is still open.
	Extend(ctx context.Context, i Incident) (changed bool, err error)
}

// Counts is what one run did.
type Counts struct {
	Accounts   int // evaluated, including the failed ones
	Opened     int
	Resolved   int
	Suppressed int // breaches ignored because of a cooldown
	Failed     int // accounts with an error
}

// Evaluator judges every account against the rules.
type Evaluator struct {
	Rules    []rules.Rule
	Cooldown time.Duration
	Metrics  Metrics
	Store    Store
	Logger   *slog.Logger
	Now      func() time.Time
}

// Run evaluates every account once, all at the same instant. A failing account
// does not stop the others; the errors are joined. It is safe to run again, or
// twice at the same time.
func (e *Evaluator) Run(ctx context.Context) (Counts, error) {
	var c Counts
	// Whole seconds: the precision of the stored expiry.
	now := e.Now().UTC().Truncate(time.Second)
	ids, err := e.Metrics.ListAccounts(ctx)
	if err != nil {
		return c, fmt.Errorf("listing accounts: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("stopped after %d of %d accounts: %w", c.Accounts, len(ids), err))
			break
		}
		c.Accounts++
		if err := e.account(ctx, id, now, &c); err != nil {
			c.Failed++
			e.Logger.ErrorContext(ctx, "account evaluation failed", "account_id", id, "error", err.Error())
			errs = append(errs, fmt.Errorf("account %s: %w", id, err))
		}
	}
	e.Logger.InfoContext(ctx, "evaluation done", "accounts", c.Accounts, "opened", c.Opened,
		"resolved", c.Resolved, "suppressed", c.Suppressed, "failed", c.Failed)
	return c, errors.Join(errs...)
}

// account evaluates one account and applies what follows from each rule.
func (e *Evaluator) account(ctx context.Context, id string, now time.Time, c *Counts) error {
	summary, err := e.Metrics.Summary(ctx, id)
	if err != nil {
		return err
	}
	var minutes []metrics.Minute
	if window := rules.MaxWindow(e.Rules); window > 0 {
		end := now.Truncate(time.Minute)
		if minutes, err = e.Metrics.Minutes(ctx, id, end.Add(-window), end); err != nil {
			return err
		}
	}
	existing, err := e.Store.Incidents(ctx, id)
	if err != nil {
		return err
	}
	// An expired incident counts as absent: DynamoDB may delete it days later.
	live := make(map[string]Incident, len(existing))
	for _, i := range existing {
		if i.ExpiresAt.After(now) {
			live[i.RuleID] = i
		}
	}
	var errs []error
	for _, result := range rules.Evaluate(e.Rules, summary, minutes, now) {
		current, found := live[result.Rule.ID]
		if err := e.apply(ctx, id, result, current, found, now, c); err != nil {
			errs = append(errs, fmt.Errorf("rule %s: %w", result.Rule.ID, err))
		}
	}
	return errors.Join(errs...)
}

// apply moves the incident of one rule. Insufficient data changes nothing: it
// does not show that a problem started or ended.
func (e *Evaluator) apply(ctx context.Context, accountID string, result rules.Result, current Incident, found bool, now time.Time, c *Counts) error {
	open := found && current.Status == Open
	switch {
	case result.State == rules.Breached && open:
		// Only past half of the TTL, so that a long problem is not written on
		// every run, nor announced again when the first TTL ends.
		if current.ExpiresAt.Sub(now) >= TTL/2 {
			return nil
		}
		current.ExpiresAt = now.Add(TTL)
		_, err := e.Store.Extend(ctx, current)
		return err
	case result.State == rules.Breached:
		if found && current.CooldownUntil.After(now) {
			c.Suppressed++
			return nil
		}
		i := Incident{
			ID:        newID(accountID, result.Rule.ID, now),
			AccountID: accountID,
			RuleID:    result.Rule.ID,
			Severity:  result.Rule.Severity,
			Status:    Open,
			Summary:   result.Summary,
			Value:     result.Value,
			OpenedAt:  now,
			ExpiresAt: now.Add(TTL),
		}
		changed, err := e.Store.Open(ctx, i)
		if changed {
			c.Opened++
			e.log(ctx, "incident opened", i)
		}
		return err
	case result.State == rules.Healthy && open:
		current.Status = Resolved
		current.ResolvedAt = now
		current.CooldownUntil = now.Add(e.Cooldown)
		current.ExpiresAt = now.Add(TTL)
		changed, err := e.Store.Resolve(ctx, current)
		if changed {
			c.Resolved++
			e.log(ctx, "incident resolved", current)
		}
		return err
	}
	return nil
}

func (e *Evaluator) log(ctx context.Context, msg string, i Incident) {
	e.Logger.InfoContext(ctx, msg, "incident_id", i.ID, "account_id", i.AccountID, "rule_id", i.RuleID)
}
