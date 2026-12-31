package router

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
)

type keyQuotaMap map[string]*quota.RemoteQuota

func (m keyQuotaMap) Get(id string) (*quota.RemoteQuota, bool) { q, ok := m[id]; return q, ok }

func TestRouteRanksLoginsByQuotaAndAvailability(t *testing.T) {
	r, snap, _, _ := setupRouterFixture(t)
	rt := snap.Routes[0]
	now := time.Now()
	r.Now = func() time.Time { return now }
	sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, rt.ID, "", nil)
	pick := func(want string) {
		t.Helper()
		sel, err := r.Select(context.Background(), snap, sig)
		if err != nil || len(sel.Candidates) == 0 || sel.Candidates[0].CredentialRef != want {
			t.Fatalf("expected %s, selection=%+v, error=%v", want, sel, err)
		}
	}
	// On balanced routes target.priority is inert, so an exact tie breaks
	// deterministically by plan ID (glm-coding/k2 < kimi-coding/k1).
	pick("k2")
	moreUsed, lessUsed := 80.0, 10.0
	r.Quotas = keyQuotaMap{
		"kimi-coding/k1": {UsagePct: &moreUsed},
		"glm-coding/k2":  {UsagePct: &lessUsed},
	}
	pick("k2")
	r.Health.EnterKeyCooldown("glm-coding", "k2", time.Minute, now)
	pick("k1")
	r.Health.ResetCooldown("glm-coding")
	pick("k2")
	r.Health.SetKeyDisabled("glm-coding", "k2", true)
	pick("k1")
}

func TestAnthropicSearchCacheAffinity(t *testing.T) {
	r, snap, _, sec := setupRouterFixture(t)
	now := time.Now()
	r.Now = func() time.Time { return now }
	plan := snap.Plans["kimi-coding"]
	model := plan.Models["kimi-k2.5"]
	model.Capabilities.WebSearch = true
	if err := sec.Set("key_extra", "fixture"); err != nil {
		t.Fatal(err)
	}
	other := *plan
	other.ID = "second-account"
	other.Credential = "key_extra"
	snap.Plans[other.ID] = &other
	rt := snap.Routes[0]
	rt.Targets = []config.Target{{Plan: plan.ID, Model: "kimi-k2.5"}, {Plan: other.ID, Model: "kimi-k2.5", Priority: 10}}
	const search = `{"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":2}],"messages":[{"role":"user","content":"lookup"}]}`
	extract := func(text string) Signals {
		return ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "shared-session", []byte(text))
	}
	warm := extract(search)
	if !warm.NeedWebSearch || warm.NeedTools {
		t.Fatalf("unexpected search signals: %+v", warm)
	}
	r.Sessions.Update(SessionCacheEntry{
		SessionKey: warm.CacheSessionKey(), LastPlan: other.ID, LastModel: "kimi-k2.5",
		LastProtocol: config.ProtocolAnthropic, LastCredentialRef: "key_extra",
		WarmPrefixTokens: 5000, LastSuccessAt: now,
	})
	sameTools := extract(`{"tools":[{"max_uses":2,"name":"web_search","type":"web_search_20250305"}],"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"web_search_tool_result"}]}]}`)
	if sameTools.TurnPhase != PhaseToolLoop || sameTools.CacheSessionKey() != warm.CacheSessionKey() {
		t.Fatal("search continuation did not preserve tool prefix and tool-loop priority")
	}
	pick := func(sig Signals) Candidate {
		t.Helper()
		sel, err := r.Select(context.Background(), snap, sig)
		if err != nil {
			t.Fatal(err)
		}
		return sel.Candidates[0]
	}
	if got := pick(sameTools); got.CredentialRef != "key_extra" || got.Scores.Continuity <= 0 || got.Scores.Cache != 0 {
		t.Fatalf("warm search must prefer the cached account: %+v", got)
	}
	newTurn := sameTools
	newTurn.TurnPhase = PhaseNewUserTurn
	if got := pick(newTurn); got.Scores.Cache <= 0 || got.Scores.Continuity != 0 {
		t.Fatalf("new user turn should score observed cache independently: %+v", got)
	}
	cacheDisabled := false
	model.Capabilities.PromptCache = &cacheDisabled
	if got := pick(newTurn); got.Scores.Cache != 0 || got.Scores.Continuity != 0 {
		t.Fatalf("explicitly disabled cache must not be credited: %+v", got)
	}
	model.Capabilities.PromptCache = nil
	changed := extract(strings.Replace(search, `"max_uses":2`, `"max_uses":3`, 1))
	if got := pick(changed); got.CredentialRef != "k1" || got.Scores.Cache != 0 {
		t.Fatalf("changed search options must start cold: %+v", got)
	}
	historyOnly := extract(`{"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"server_tool_use","name":"web_search"}]},{"role":"user","content":"continue"}]}`)
	if !historyOnly.NeedWebSearch || historyOnly.CacheSessionKey() == warm.CacheSessionKey() {
		t.Fatal("search history without a declaration still requires native search")
	}
	r.Health.EnterKeyCooldown(other.ID, "key_extra", time.Minute, now)
	if got := pick(sameTools); got.CredentialRef != "k1" || got.Scores.Continuity != 0 {
		t.Fatalf("cooled account must not confer affinity on another account: %+v", got)
	}
}
