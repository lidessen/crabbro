package quota

import (
	"errors"
	"time"
)

const (
	ScopeFiveHour      = "fiveHour"
	ScopeWeekly        = "weekly"
	exhaustedWindowPct = 99.0
	autoResetBudget    = 45 * time.Second
)

// Sentinel redemption errors. They are safe to surface: they carry no
// provider identifiers, secrets, or raw response bodies.
var (
	ErrResetInFlight    = errors.New("a reset is already in progress for this plan")
	ErrResetCooldown    = errors.New("reset minimum interval has not elapsed")
	ErrResetNoCoupons   = errors.New("no available reset coupons for the requested scope")
	ErrResetUnsupported = errors.New("plan does not support reset coupons")
	// ErrResetWeeklyUsageLow marks an automatic weekly redemption withheld by
	// the usage guard: a matching coupon exists, but the weekly window is not
	// consumed enough (or its usage is unknown) to justify spending it. It is
	// distinct from ErrResetNoCoupons so refusals are not mistaken for an
	// empty inventory.
	ErrResetWeeklyUsageLow = errors.New("weekly coupon withheld: weekly window usage is below the required minimum")
)

// windowNameForScope maps an internal scope onto the sanitized window name
// reported by provider quota snapshots.
func windowNameForScope(scope string) string {
	if scope == ScopeWeekly {
		return "Weekly"
	}
	return "5 hours"
}
