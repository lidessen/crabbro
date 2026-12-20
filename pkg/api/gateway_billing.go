package api

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Plan billing/subscription kinds. Omitted (empty) means unspecified so legacy
// plans and minimal provider configs never carry fabricated commercial facts.
const (
	BillingKindSubscription = "subscription"
	BillingKindTokenPass    = "token-pass"
	BillingKindCredit       = "credit"
	BillingKindPayAsYouGo   = "pay-as-you-go"
	BillingKindCustom       = "custom"
)

// Plan billing cost/renewal cycles.
const (
	BillingCycleHourly    = "hourly"
	BillingCycleDaily     = "daily"
	BillingCycleWeekly    = "weekly"
	BillingCycleMonthly   = "monthly"
	BillingCycleQuarterly = "quarterly"
	BillingCycleAnnual    = "annual"
	BillingCycleOneTime   = "one-time"
	BillingCycleUsage     = "usage"
	BillingCycleCustom    = "custom"
)

// Plan allowance/credit natures.
const (
	BillingAllowanceRecurring = "recurring"
	BillingAllowanceExpiring  = "expiring"
	BillingAllowanceRollover  = "rollover"
	BillingAllowanceMetered   = "metered"
)

// BillingOption describes one entry in a centralized billing vocabulary list.
type BillingOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// BillingKinds is the single source of truth for plan subscription types.
var BillingKinds = []BillingOption{
	{Value: BillingKindSubscription, Label: "Subscription", Description: "Fixed recurring plan with included period allowance"},
	{Value: BillingKindTokenPass, Label: "Token pass", Description: "Time-limited purchased token or credit pass"},
	{Value: BillingKindCredit, Label: "Credit balance", Description: "Prepaid or granted credit pool"},
	{Value: BillingKindPayAsYouGo, Label: "Pay as you go", Description: "Metered usage billed per token or request"},
	{Value: BillingKindCustom, Label: "Custom", Description: "Other billing or subscription arrangement"},
}

// BillingCycles is the single source of truth for plan billing cycles.
var BillingCycles = []BillingOption{
	{Value: BillingCycleHourly, Label: "Hourly"},
	{Value: BillingCycleDaily, Label: "Daily"},
	{Value: BillingCycleWeekly, Label: "Weekly"},
	{Value: BillingCycleMonthly, Label: "Monthly"},
	{Value: BillingCycleQuarterly, Label: "Quarterly"},
	{Value: BillingCycleAnnual, Label: "Annual"},
	{Value: BillingCycleOneTime, Label: "One-time"},
	{Value: BillingCycleUsage, Label: "Usage-based"},
	{Value: BillingCycleCustom, Label: "Custom"},
}

// BillingAllowances is the single source of truth for plan allowance natures.
var BillingAllowances = []BillingOption{
	{Value: BillingAllowanceRecurring, Label: "Recurring", Description: "Resets each billing cycle"},
	{Value: BillingAllowanceExpiring, Label: "Expiring", Description: "Expires at a fixed deadline"},
	{Value: BillingAllowanceRollover, Label: "Rollover", Description: "Unused allowance carries over"},
	{Value: BillingAllowanceMetered, Label: "Metered", Description: "No included allowance; billed per use"},
}

// PlanBilling carries optional structured subscription and billing metadata for
// a gateway plan. Every field is optional; empty values remain unspecified.
type PlanBilling struct {
	Kind      string `yaml:"kind,omitempty" json:"kind,omitempty"`
	Cycle     string `yaml:"cycle,omitempty" json:"cycle,omitempty"`
	Allowance string `yaml:"allowance,omitempty" json:"allowance,omitempty"`
	ExpiresAt string `yaml:"expiresAt,omitempty" json:"expiresAt,omitempty"`
}

// IsEmpty reports whether no billing metadata fields are populated.
func (b *PlanBilling) IsEmpty() bool {
	if b == nil {
		return true
	}
	return strings.TrimSpace(b.Kind) == "" &&
		strings.TrimSpace(b.Cycle) == "" &&
		strings.TrimSpace(b.Allowance) == "" &&
		strings.TrimSpace(b.ExpiresAt) == ""
}

// Clone returns an independent copy of b, or nil if b is nil.
func (b *PlanBilling) Clone() *PlanBilling {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

// Normalized trims surrounding whitespace on all fields and returns nil when
// the resulting struct is empty.
func (b *PlanBilling) Normalized() *PlanBilling {
	if b == nil {
		return nil
	}
	n := &PlanBilling{
		Kind:      strings.TrimSpace(b.Kind),
		Cycle:     strings.TrimSpace(b.Cycle),
		Allowance: strings.TrimSpace(b.Allowance),
		ExpiresAt: strings.TrimSpace(b.ExpiresAt),
	}
	if n.IsEmpty() {
		return nil
	}
	return n
}

func validBillingOption(opts []BillingOption, value string) bool {
	return slices.ContainsFunc(opts, func(opt BillingOption) bool { return opt.Value == value })
}

func billingOptionLabel(opts []BillingOption, value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return "Unspecified"
	}
	for _, opt := range opts {
		if opt.Value == v {
			return opt.Label
		}
	}
	return v
}

func billingOptionValues(opts []BillingOption) []string {
	out := make([]string, len(opts))
	for i, opt := range opts {
		out[i] = opt.Value
	}
	return out
}

// BillingKindValues returns the allowed kind enum values.
func BillingKindValues() []string { return billingOptionValues(BillingKinds) }

// BillingCycleValues returns the allowed cycle enum values.
func BillingCycleValues() []string { return billingOptionValues(BillingCycles) }

// BillingAllowanceValues returns the allowed allowance enum values.
func BillingAllowanceValues() []string { return billingOptionValues(BillingAllowances) }

// BillingKindLabel returns a human-readable English label for kind.
func BillingKindLabel(kind string) string { return billingOptionLabel(BillingKinds, kind) }

// BillingCycleLabel returns a human-readable English label for cycle.
func BillingCycleLabel(cycle string) string { return billingOptionLabel(BillingCycles, cycle) }

// BillingAllowanceLabel returns a human-readable English label for allowance.
func BillingAllowanceLabel(allowance string) string {
	return billingOptionLabel(BillingAllowances, allowance)
}

// Validate checks populated billing fields against the centralized vocabulary
// and verifies ExpiresAt is valid RFC3339 when provided.
func (b *PlanBilling) Validate() error {
	n := b.Normalized()
	if n == nil {
		return nil
	}
	if n.Kind != "" && !validBillingOption(BillingKinds, n.Kind) {
		return fmt.Errorf("unknown billing kind %q (want one of %s)", n.Kind, strings.Join(BillingKindValues(), ", "))
	}
	if n.Cycle != "" && !validBillingOption(BillingCycles, n.Cycle) {
		return fmt.Errorf("unknown billing cycle %q (want one of %s)", n.Cycle, strings.Join(BillingCycleValues(), ", "))
	}
	if n.Allowance != "" && !validBillingOption(BillingAllowances, n.Allowance) {
		return fmt.Errorf("unknown billing allowance %q (want one of %s)", n.Allowance, strings.Join(BillingAllowanceValues(), ", "))
	}
	if n.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, n.ExpiresAt); err != nil {
			return fmt.Errorf("invalid billing expiresAt %q (want RFC3339 timestamp)", n.ExpiresAt)
		}
	}
	return nil
}

// ParseExpiresAt parses ExpiresAt as an RFC3339 UTC timestamp when present.
func (b *PlanBilling) ParseExpiresAt() (time.Time, bool) {
	if b == nil {
		return time.Time{}, false
	}
	raw := strings.TrimSpace(b.ExpiresAt)
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// IsMetered reports whether the plan is explicitly pay-as-you-go / metered.
func (b *PlanBilling) IsMetered() bool {
	if b == nil {
		return false
	}
	return b.Allowance == BillingAllowanceMetered || (b.Allowance == "" && b.Kind == BillingKindPayAsYouGo)
}

// IsRollover reports whether unused allowance explicitly rolls over.
func (b *PlanBilling) IsRollover() bool {
	return b != nil && b.Allowance == BillingAllowanceRollover
}

// IsRecurring reports whether the plan carries an included recurring allowance.
// Explicit rollover or metered allowance overrides the subscription kind default.
func (b *PlanBilling) IsRecurring() bool {
	if b == nil || b.IsMetered() || b.IsRollover() {
		return false
	}
	return b.Allowance == BillingAllowanceRecurring || (b.Allowance == "" && b.Kind == BillingKindSubscription)
}

// ExpiringDeadline returns the expiry timestamp when the plan represents a
// non-rollover, non-metered allowance or pass with a valid RFC3339 expiry.
func (b *PlanBilling) ExpiringDeadline() (time.Time, bool) {
	if b == nil || b.IsMetered() || b.IsRollover() {
		return time.Time{}, false
	}
	return b.ParseExpiresAt()
}

// Summary formats a concise English description of the plan's billing metadata,
// returning "Unspecified" when empty.
func (b *PlanBilling) Summary() string {
	n := b.Normalized()
	if n == nil {
		return "Unspecified"
	}
	var parts []string
	if n.Kind != "" {
		parts = append(parts, BillingKindLabel(n.Kind))
	}
	if n.Cycle != "" {
		parts = append(parts, BillingCycleLabel(n.Cycle))
	}
	if n.Allowance != "" {
		parts = append(parts, BillingAllowanceLabel(n.Allowance))
	}
	if len(parts) == 0 && n.ExpiresAt != "" {
		return "Unspecified"
	}
	return strings.Join(parts, " · ")
}

// GatewayPlanMetadataRequest updates optional non-secret display and billing
// metadata for one existing gateway plan. Nil fields leave the existing YAML
// value untouched; an empty Description or empty Billing clears that key.
type GatewayPlanMetadataRequest struct {
	Description *string      `json:"description,omitempty"`
	Billing     *PlanBilling `json:"billing,omitempty"`
}
