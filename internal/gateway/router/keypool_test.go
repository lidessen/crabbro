package router

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
)

type keyQuotaMap map[string]*quota.RemoteQuota

func (m keyQuotaMap) Get(id string) (*quota.RemoteQuota, bool) { q, ok := m[id]; return q, ok }

func TestKeyPoolOrderingAndAvailability(t *testing.T) {
	r, snap, _, sec := setupRouterFixture(t)
	p := snap.Plans["kimi-coding"]
	if err := sec.Set("key_extra", "fixture"); err != nil {
		t.Fatal(err)
	}
	p.Credentials = &config.CredentialPool{Refs: []string{"k1", "key_extra", "missing"}}
	rt := snap.Routes[0]
	now := time.Now()
	pick := func() Candidate {
		return r.evalTargets(snap, rt, Signals{Protocol: config.ProtocolAnthropic}, config.TierStrong, SessionCacheEntry{}, false, now, false)[0]
	}
	if got := pick().CredentialRefs; !reflect.DeepEqual(got, []string{"k1", "key_extra"}) {
		t.Fatalf("priority: %v", got)
	}
	p.Credentials.Strategy = "round-robin"
	if got := pick().CredentialRefs; !reflect.DeepEqual(got, []string{"k1", "key_extra"}) {
		t.Fatalf("first rotation: %v", got)
	}
	if got := pick().CredentialRefs; !reflect.DeepEqual(got, []string{"key_extra", "k1"}) {
		t.Fatalf("second rotation: %v", got)
	}
	p.Credentials.Strategy = "quota-weighted"
	used := 80.0
	r.Quotas = keyQuotaMap{p.ID + "/k1": {UsagePct: &used}}
	if got := pick().CredentialRefs; !reflect.DeepEqual(got, []string{"key_extra", "k1"}) {
		t.Fatalf("quota order: %v", got)
	}
	r.Health.EnterKeyCooldown(p.ID, "k1", time.Minute, now)
	if got := pick().CredentialRefs; !reflect.DeepEqual(got, []string{"key_extra"}) {
		t.Fatalf("one cooling: %v", got)
	}
	r.Health.EnterKeyCooldown(p.ID, "key_extra", time.Minute, now)
	if got := pick(); got.Eligible || got.RejectReason != "no available credentials" {
		t.Fatalf("all unavailable: %+v", got)
	}
	r.Health.ResetCooldown(p.ID)
	if got := pick().CredentialRefs; len(got) != 2 {
		t.Fatalf("reset: %v", got)
	}
}

func TestQuotaWeightedUsesSyncedCredentialSnapshots(t *testing.T) {
	r, snap, _, sec := setupRouterFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		remaining := 20
		if strings.Contains(req.Header.Get("Authorization"), "second-value") {
			remaining = 90
		}
		fmt.Fprintf(w, `{"code":0,"data":{"limits":[{"unit":3,"usage":100,"remaining":%d}]}}`, remaining)
	}))
	defer server.Close()
	if err := sec.Set("second", "second-value"); err != nil {
		t.Fatal(err)
	}
	p := snap.Plans["kimi-coding"]
	p.ID = "zcode"
	p.Endpoints[config.ProtocolAnthropic].BaseURL = server.URL
	p.Credentials = &config.CredentialPool{Strategy: "quota-weighted", Refs: []string{"k1", "second"}}
	syncer := quota.New(sec, t.TempDir())
	syncer.Refresh(context.Background(), map[string]*config.Plan{p.ID: p})
	r.Quotas = syncer
	got := r.evalTargets(snap, snap.Routes[0], Signals{Protocol: config.ProtocolAnthropic}, config.TierStrong, SessionCacheEntry{}, false, time.Now(), false)[0].CredentialRefs
	if !reflect.DeepEqual(got, []string{"second", "k1"}) {
		t.Fatalf("quota order: %v", got)
	}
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
	plan.Credentials = &config.CredentialPool{Refs: []string{"k1", "key_extra"}}
	const search = `{"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":2}],"messages":[{"role":"user","content":"lookup"}]}`
	extract := func(text string) Signals {
		return ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "shared-session", []byte(text))
	}
	warm := extract(search)
	if !warm.NeedWebSearch || warm.NeedTools {
		t.Fatalf("unexpected search signals: %+v", warm)
	}
	r.Sessions.Update(SessionCacheEntry{
		SessionKey: warm.CacheSessionKey(), LastPlan: plan.ID, LastModel: "kimi-k2.5",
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
	if got := pick(sameTools); got.CredentialRefs[0] != "key_extra" || got.Scores.Continuity <= 0 || got.Scores.Cache != 0 {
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
	if got := pick(changed); got.CredentialRefs[0] != "k1" || got.Scores.Cache != 0 {
		t.Fatalf("changed search options must start cold: %+v", got)
	}
	historyOnly := extract(`{"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"server_tool_use","name":"web_search"}]},{"role":"user","content":"continue"}]}`)
	if !historyOnly.NeedWebSearch || historyOnly.CacheSessionKey() == warm.CacheSessionKey() {
		t.Fatal("search history without a declaration still requires native search")
	}
	r.Health.EnterKeyCooldown(plan.ID, "key_extra", time.Minute, now)
	if got := pick(sameTools); got.CredentialRefs[0] != "k1" || got.Scores.Continuity != 0 {
		t.Fatalf("cooled account must not confer affinity on another account: %+v", got)
	}
}

func TestKeyModelCooldownAndDisableRouting(t *testing.T) {
	r, snap, _, sec := setupRouterFixture(t)
	p := snap.Plans["kimi-coding"]
	if err := sec.Set("second", "fixture"); err != nil {
		t.Fatal(err)
	}
	p.Credentials = &config.CredentialPool{Refs: []string{"k1", "second"}}
	p.Models["model-b"] = p.Models["kimi-k2.5"]
	rt := snap.Routes[0]
	rt.Targets = []config.Target{{Plan: p.ID, Model: "kimi-k2.5"}, {Plan: p.ID, Model: "model-b"}}
	now := time.Now()
	r.Health.EnterKeyCooldownWithReason(p.ID, "k1", "payment or quota required (402)", time.Minute, now)
	r.Health.EnterKeyModelCooldown(p.ID, "second", "kimi-k2.5", "rate limited (429)", time.Minute, now)
	candidates := r.evalTargets(snap, rt, Signals{Protocol: config.ProtocolAnthropic}, config.TierStrong, SessionCacheEntry{}, false, now, false)
	if candidates[0].Eligible || !candidates[1].Eligible || !reflect.DeepEqual(candidates[1].CredentialRefs, []string{"second"}) {
		t.Fatalf("candidates: %+v", candidates)
	}
	if !r.Health.SnapshotWithCredentials(p.ID, []string{"k1", "second"}, now).Healthy {
		t.Fatal("plan should remain healthy")
	}
	r.Health.ResetKeyCooldown(p.ID, "second", "kimi-k2.5")
	if r.Health.IsKeyModelCooling(p.ID, "second", "kimi-k2.5", now) || !r.Health.IsKeyCooling(p.ID, "k1", now) {
		t.Fatal("reset affected wrong cooldown")
	}
	r.Health.SetKeyDisabled(p.ID, "second", true)
	r.Health.ResetCooldown(p.ID)
	candidates = r.evalTargets(snap, rt, Signals{Protocol: config.ProtocolAnthropic}, config.TierStrong, SessionCacheEntry{}, false, now, false)
	if !r.Health.IsKeyDisabled(p.ID, "second") || !reflect.DeepEqual(candidates[0].CredentialRefs, []string{"k1"}) {
		t.Fatalf("disabled key routed: %+v", candidates[0])
	}
}
