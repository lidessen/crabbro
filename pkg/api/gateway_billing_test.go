package api

import (
	"testing"
	"time"
)

func TestPlanBillingVocabularyAndValidation(t *testing.T) {
	if got := (*PlanBilling)(nil).Summary(); got != "Unspecified" {
		t.Fatalf("nil Summary() = %q, want Unspecified", got)
	}
	if got := (&PlanBilling{}).Summary(); got != "Unspecified" {
		t.Fatalf("empty Summary() = %q, want Unspecified", got)
	}
	if got := BillingKindLabel(""); got != "Unspecified" {
		t.Fatalf("empty kind label = %q, want Unspecified", got)
	}
	if got := BillingKindLabel("future-plan"); got != "future-plan" {
		t.Fatalf("extensible kind label = %q, want raw value", got)
	}

	valid := &PlanBilling{
		Kind:      BillingKindTokenPass,
		Cycle:     BillingCycleOneTime,
		Allowance: BillingAllowanceExpiring,
		ExpiresAt: "2027-01-15T00:00:00Z",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid billing rejected: %v", err)
	}
	if got := valid.Summary(); got != "Token pass · One-time · Expiring" {
		t.Fatalf("Summary() = %q", got)
	}
	if exp, ok := valid.ExpiringDeadline(); !ok || !exp.Equal(time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ExpiringDeadline() = (%v, %v)", exp, ok)
	}

	for _, bad := range []*PlanBilling{
		{Kind: "unknown"},
		{Cycle: "decade"},
		{Allowance: "infinite"},
		{ExpiresAt: "not-a-date"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}
}

func TestPlanBillingNaturePredicates(t *testing.T) {
	sub := &PlanBilling{Kind: BillingKindSubscription}
	if !sub.IsRecurring() || sub.IsMetered() || sub.IsRollover() {
		t.Fatalf("subscription default mismatch: %+v", sub)
	}
	subRollover := &PlanBilling{Kind: BillingKindSubscription, Allowance: BillingAllowanceRollover, ExpiresAt: "2027-01-01T00:00:00Z"}
	if subRollover.IsRecurring() || !subRollover.IsRollover() {
		t.Fatalf("explicit rollover must override subscription default: %+v", subRollover)
	}
	if _, ok := subRollover.ExpiringDeadline(); ok {
		t.Fatal("rollover plan must not expose expiring deadline")
	}
	payg := &PlanBilling{Kind: BillingKindPayAsYouGo, ExpiresAt: "2027-01-01T00:00:00Z"}
	if !payg.IsMetered() || payg.IsRecurring() {
		t.Fatalf("pay-as-you-go mismatch: %+v", payg)
	}
	if _, ok := payg.ExpiringDeadline(); ok {
		t.Fatal("pay-as-you-go plan must not expose expiring deadline")
	}
	credit := &PlanBilling{Kind: BillingKindCredit}
	if credit.IsMetered() || credit.IsRollover() || credit.IsRecurring() {
		t.Fatalf("bare credit should stay neutral: %+v", credit)
	}
}
