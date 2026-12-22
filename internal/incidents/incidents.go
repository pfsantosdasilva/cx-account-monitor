// Package incidents opens one incident per problem of an account and resolves it
// when the account is healthy again.
package incidents

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/rules"
)

// Status is where an incident is in its life cycle.
type Status string

// The statuses.
const (
	Open     Status = "open"
	Resolved Status = "resolved"
)

// TTL is how long an incident is kept after it was opened, resolved or last
// confirmed. It must not be shorter than the longest cooldown, or a resolved
// incident would be forgotten before its cooldown is over.
const TTL = 24 * time.Hour

// Incident is one problem of one account, as judged by one rule. An account has
// at most one per rule: a new one replaces the old.
type Incident struct {
	ID        string
	AccountID string
	RuleID    string
	Severity  rules.Severity
	Status    Status
	Summary   string
	Value     float64 // observed when opened, in the unit of the rule
	OpenedAt  time.Time
	// ResolvedAt and CooldownUntil are zero while the incident is open.
	ResolvedAt    time.Time
	CooldownUntil time.Time
	ExpiresAt     time.Time
}

// newID derives the id from what makes an incident unique. The separator cannot
// appear in a rule id or a timestamp, so different inputs cannot join into the
// same string, and hashing keeps the id short whatever the account id.
func newID(accountID, ruleID string, openedAt time.Time) string {
	sum := sha256.Sum256([]byte(accountID + "\x00" + ruleID + "\x00" + openedAt.UTC().Format(time.RFC3339Nano)))
	return "INC-" + hex.EncodeToString(sum[:16])
}
