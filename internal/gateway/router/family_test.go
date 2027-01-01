package router

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	wire "github.com/lidessen/crabbro/pkg/api"
)

func familyFixture(t *testing.T) (*Router, *config.Snapshot, time.Time) {
	t.Helper()
	r, snap, _, _ := setupRouterFixture(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	snap.Plans["kimi-coding"].Models["kimi-k2.5"].ModelFamily = "moonshot"
	snap.Plans["glm-coding"].Models["glm-4.7"].ModelFamily = "glm"
	return r, snap, now
}

func TestFamilyConstraintNarrowingAcrossBandsAndFallback(t *testing.T) {
	r, snap, _ := familyFixture(t)
	// Make the excluded target maximally attractive across soft/fallback/metered bands.
	snap.Routes[0].Policy.Preset = config.PresetBalanced
	snap.Routes[0].Targets[0].Fallback = true
	snap.Plans["kimi-coding"].Billing = &wire.PlanBilling{Kind: wire.BillingKindPayAsYouGo}

	sig := contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"glm"}
	sel, err := r.Select(context.Background(), snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if len(sel.Candidates) != 1 || sel.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("OnlyFamilies selected %+v, want only glm-coding", sel.Candidates)
	}
	if len(sel.AllEvaluated) != 2 {
		t.Fatalf("expected both targets evaluated, got %d", len(sel.AllEvaluated))
	}
	for _, c := range sel.AllEvaluated {
		if c.Plan.ID == "kimi-coding" {
			if c.Eligible || c.rejectKind != rejectKindFamilyExcluded {
				t.Fatalf("excluded fallback/metered target leaked: %+v", c)
			}
		}
	}

	// Exclude-only monotonic narrowing behaves identically.
	sig = contextWindowSignals("coding-main", 1000)
	sig.ExcludeFamilies = []string{"moonshot"}
	sel, err = r.Select(context.Background(), snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if len(sel.Candidates) != 1 || sel.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("ExcludeFamilies selected %+v, want glm-coding", sel.Candidates)
	}
}

func TestFamilyConstraintUnknownFamilyFailsClosed(t *testing.T) {
	r, snap, _ := familyFixture(t)
	snap.Plans["glm-coding"].Models["glm-4.7"].ModelFamily = ""

	sig := contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"glm"}
	_, err := r.Select(context.Background(), snap, sig)
	if !errors.Is(err, ErrFamilyConstraintUnsatisfiable) {
		t.Fatalf("unknown family with Only must fail closed 422, got %v", err)
	}

	sig = contextWindowSignals("coding-main", 1000)
	sig.ExcludeFamilies = []string{"moonshot"}
	// glm unknown is excluded, kimi is explicitly excluded => zero configured matches.
	_, err = r.Select(context.Background(), snap, sig)
	if !errors.Is(err, ErrFamilyConstraintUnsatisfiable) {
		t.Fatalf("unknown sibling with Exclude must fail closed 422, got %v", err)
	}

	// Unknown sibling is ignored when a known allowed family exists.
	sig = contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"moonshot"}
	sel, err := r.Select(context.Background(), snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if len(sel.Candidates) != 1 || sel.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("known family should route despite unknown sibling: %+v", sel.Candidates)
	}
}

func TestFamilyConstraintValidation(t *testing.T) {
	sig := contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"moonshot"}
	sig.ExcludeFamilies = []string{"moonshot", "glm"}
	if err := sig.ValidateFamilyConstraints(); !errors.Is(err, ErrInvalidFamilyConstraint) {
		t.Fatalf("contradiction err = %v, want invalid family constraint", err)
	}

	// Partial overlap is valid because Only is not fully negated.
	sig.OnlyFamilies = []string{"moonshot", "glm"}
	sig.ExcludeFamilies = []string{"glm"}
	if err := sig.ValidateFamilyConstraints(); err != nil {
		t.Fatalf("non-contradictory constraints rejected: %v", err)
	}

	only, exclude, err := ParseFamilyConstraintHeaders(http.Header{
		HeaderOnlyFamilies:    {"openai, glm"},
		HeaderExcludeFamilies: {"anthropic"},
	})
	if err != nil || !slices.Equal(only, []string{"openai", "glm"}) || !slices.Equal(exclude, []string{"anthropic"}) {
		t.Fatalf("parse = only %v exclude %v err %v", only, exclude, err)
	}
	for _, h := range []http.Header{
		{HeaderOnlyFamilies: {"OpenAI"}},
		{HeaderOnlyFamilies: {""}},
		{HeaderExcludeFamilies: {"openai,"}},
		{HeaderOnlyFamilies: {"openai"}, HeaderExcludeFamilies: {"openai"}},
	} {
		if _, _, err := ParseFamilyConstraintHeaders(h); !errors.Is(err, ErrInvalidFamilyConstraint) {
			t.Fatalf("malformed header %v err = %v, want invalid", h, err)
		}
	}
}

func TestFamilyConstraintErrorSemantics429ScopedToEligibleSubset(t *testing.T) {
	r, snap, now := familyFixture(t)
	// Excluded family has an earlier retry and must not influence Retry-After.
	r.Health.EnterKeyModelCooldown("glm-coding", "k2", "glm-4.7", "rate limited (429)", 10*time.Second, now)
	r.Health.EnterKeyModelCooldown("kimi-coding", "k1", "kimi-k2.5", "rate limited (429)", 90*time.Second, now)

	sig := contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"moonshot"}
	_, err := r.Select(context.Background(), snap, sig)
	var re *RateLimitError
	if !errors.As(err, &re) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected RateLimitError, got %v", err)
	}
	if re.RetryAfter != 90*time.Second {
		t.Fatalf("RetryAfter = %v, want 90s from eligible family only", re.RetryAfter)
	}
}

func TestFamilyConstraintErrorSemantics503TransientCooldown(t *testing.T) {
	r, snap, now := familyFixture(t)
	r.Health.EnterModelCooldown("glm-coding", "glm-4.7", "upstream server error (502)", 30*time.Second, now)
	// Excluded transient target should not turn an otherwise satisfiable
	// constraint into 503; only the eligible family matters.
	r.Health.EnterKeyModelCooldown("kimi-coding", "k1", "kimi-k2.5", "transport error", 30*time.Second, now)

	sig := contextWindowSignals("coding-main", 1000)
	sig.OnlyFamilies = []string{"glm"}
	_, err := r.Select(context.Background(), snap, sig)
	var ue *UpstreamUnavailableError
	if !errors.As(err, &ue) || !errors.Is(err, ErrUpstreamTargetsUnavailable) {
		t.Fatalf("expected UpstreamUnavailableError, got %v", err)
	}
	if errors.Is(err, ErrRateLimited) {
		t.Fatalf("transient upstream cooldown must not be 429: %v", err)
	}
}

func TestServedFamilyStoreEvictsLeastRecentlyUsed(t *testing.T) {
	if got := NewServedFamilyStore().cap; got != 4096 {
		t.Fatalf("default ServedFamilyStore cap = %d, want 4096", got)
	}
	store := newServedFamilyStore(2)
	store.Record("ses-a", "openai", "gpt-a")
	store.Record("ses-b", "glm", "glm-a")
	if _, ok := store.Get("ses-a"); !ok {
		t.Fatal("ses-a missing before eviction")
	}
	// ses-a was just accessed, so ses-b is the least recently used entry.
	store.Record("ses-c", "anthropic", "claude-a")
	if summary, ok := store.Get("ses-b"); ok || len(summary.ServedFamilies) != 0 {
		t.Fatalf("evicted ses-b still present: %+v ok=%v", summary, ok)
	}
	if summary, ok := store.Get("ses-a"); !ok || !slices.Equal(summary.ServedFamilies, []string{"openai"}) || summary.RequestCount != 1 {
		t.Fatalf("ses-a after eviction = %+v ok=%v", summary, ok)
	}
	if summary, ok := store.Get("ses-c"); !ok || !slices.Equal(summary.ServedFamilies, []string{"anthropic"}) {
		t.Fatalf("ses-c = %+v ok=%v", summary, ok)
	}
	// Updating an existing key refreshes it without evicting a sibling.
	store.Record("ses-a", "glm", "glm-a")
	if summary, ok := store.Get("ses-a"); !ok || !slices.Equal(summary.ServedFamilies, []string{"glm", "openai"}) || summary.RequestCount != 2 {
		t.Fatalf("updated ses-a = %+v ok=%v", summary, ok)
	}
	if summary, ok := store.Get("ses-c"); !ok || !slices.Equal(summary.ServedFamilies, []string{"anthropic"}) {
		t.Fatalf("ses-c evicted by existing-key update: %+v ok=%v", summary, ok)
	}
	// ses-c is now most recently used, so ses-a is evicted by the next new key.
	store.Record("ses-b", "openai", "gpt-b")
	if _, ok := store.Get("ses-a"); ok {
		t.Fatal("ses-a not evicted as least recently used")
	}
	if summary, ok := store.Get("ses-b"); !ok || !slices.Equal(summary.ServedFamilies, []string{"openai"}) {
		t.Fatalf("ses-b = %+v ok=%v", summary, ok)
	}
}

func TestFamilyConstraintEstimateWarmGravityNoLeak(t *testing.T) {
	r, snap, now := familyFixture(t)
	r.Sessions.Update(SessionCacheEntry{
		SessionKey:       "ses_warm",
		LastPlan:         "kimi-coding",
		LastModel:        "kimi-k2.5",
		WarmPrefixTokens: 50000,
		LastSuccessAt:    now.Add(-30 * time.Second),
	})
	body := []byte(`{"model":"coding-main","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":"next step"}]}`)
	base := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "ses_warm", body)
	unconstrained, err := r.Select(context.Background(), snap, base)
	if err != nil {
		t.Fatal(err)
	}
	if unconstrained.CacheGravityMax <= 0 {
		t.Fatalf("test setup expected warm gravity > 0, got %v", unconstrained.CacheGravityMax)
	}

	constrained := base
	constrained.OnlyFamilies = []string{"glm"}
	sel, err := r.Select(context.Background(), snap, constrained)
	if err != nil {
		t.Fatal(err)
	}
	if sel.CacheGravityMax != 0 {
		t.Fatalf("excluded warm family leaked gravity: %v", sel.CacheGravityMax)
	}
	if len(sel.Candidates) != 1 || sel.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("warm-cache pin leaked across excluded family: %+v", sel.Candidates)
	}
}
