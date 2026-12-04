package main

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/lidessen/crabbro/pkg/api"
)

// gwFrame renders the Gateway panels against a common snapshot for text assertions.
func gwFrame(t *testing.T, st store) *ui.Tester {
	t.Helper()
	return gwFrameApp(t, newAppForTest(st, 1))
}

// newAppForTest builds an app holding st with the usage range selected by
// winIdx, the range mirrored as the sync goroutine would have it after a
// frame. The selected range is view state, so it is set on the app, not the
// store.
func newAppForTest(st store, winIdx int) *app {
	a := newApp(nil, context.Background())
	a.st = st
	a.page = pageGateway
	a.gwUsageWinIdx = winIdx
	a.mirrorView()
	return a
}

// gwFrameApp mounts the panels together so assertions can compare independent
// endpoint answers. Workspace navigation is exercised through the app view.
func gwFrameApp(t *testing.T, a *app) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func(c *ui.Context) {
		p := applyPal(c)
		a.pal = p
		st := a.snapshotState()
		ui.Column(c).FillWidth().Children(func() {
			gwConnectionState(c, p, st)
			a.gwStatusCard(c, p, st)
			a.gwPlansCard(c, p, st)
			a.gwRoutesCard(c, p, st)
			a.gwUsageCard(c, p, st)
			a.gwSecretsCard(c, p, st)
		})
	}, 1280, 820)
	tt.Frame()
	return tt
}

// gwPlanStore is two plans on an enabled gateway: one healthy that still
// carries its persistent historical last cooldown reason, and one cooling
// with its current cooldown reason. The store reads as one after a
// successful snapshot: every endpoint answered. The fields mirror the API
// split: LastError only while unhealthy, HistoricalLastError only once
// healthy again.
func gwPlanStore(until time.Time) store {
	return store{
		conn:          connConnected,
		gwStatusFetch: gwFresh,
		gwPlansFetch:  gwFresh,
		gwStatus: api.GatewayStatusResponse{
			Enabled:      true,
			ListenAddr:   "127.0.0.1:8081",
			PlanCount:    2,
			RouteCount:   1,
			HealthyPlans: 1,
			CoolingPlans: 1,
		},
		gwPlans: []api.GatewayPlanStatus{
			{
				ID:         "glm-coding",
				Enabled:    true,
				Credential: "glm_key",
				HasSecret:  true,
				Endpoints:  []string{"anthropic"},
				Models:     []string{"glm-4.7"},
				Healthy:    true,
				// Persistent: it outlives the cooldown it came from, and the
				// API reports it on HistoricalLastError once the plan is
				// healthy again.
				HistoricalLastError: "429 rate limited",
			},
			{
				ID:            "codex-sub",
				Enabled:       true,
				Credential:    "codex_key",
				HasSecret:     true,
				Endpoints:     []string{"openai-responses"},
				Models:        []string{"gpt-5-codex"},
				Healthy:       false,
				CooldownUntil: &until,
				CooldownScope: "plan",
				LastError:     "quota exhausted",
			},
		},
	}
}

// The plan out of cooldown must say so about the plan, not claim the
// provider is healthy, and the count in the status card must agree. A plan
// whose credential secret is missing cannot be routed to at all, so it must
// not claim Ready even when no plan-level cooldown is active.
func TestGatewayPlanNotCoolingIsNotProviderHealthy(t *testing.T) {
	st := gwPlanStore(time.Now().Add(90 * time.Second))
	if !st.gwPlans[0].HasSecret {
		t.Fatal("the not-cooling fixture plan needs its secret for the Ready case to be about cooldown only")
	}
	tt := gwFrame(t, st)
	if !tt.HasText("Ready") {
		t.Error("a plan without plan-level cooldown should say it is the plan that is not cooling")
	}
	if tt.HasText("Healthy") || tt.HasText("Provider healthy") {
		t.Error("no active plan cooldown is not a provider health verdict; the label Healthy must not appear")
	}
	if !tt.HasText("not cooling") {
		t.Error("the status card plan count should say not cooling, not healthy")
	}

	// The same not-cooling plan without its credential secret is ineligible
	// for routing: it must say the credential is missing, never Ready.
	st.gwPlans[0].HasSecret = false
	tt = gwFrame(t, st)
	if tt.HasText("Ready") {
		t.Error("a plan whose secret is missing is ineligible for routing and must not claim Ready")
	}
	if !tt.HasText("Missing credential") {
		t.Error("a plan whose secret is missing should say the credential is missing")
	}
	if tt.HasText("Healthy") || tt.HasText("Provider healthy") {
		t.Error("a missing credential is not a provider health verdict; the label Healthy must not appear")
	}
}

// A cooling plan shows its remaining time, and one whose remaining time the
// API does not report says that instead of implying there is none.
func TestGatewayCoolingPlanShowsRemainingTimeOrItsAbsence(t *testing.T) {
	tt := gwFrame(t, gwPlanStore(time.Now().Add(90*time.Second)))
	if !tt.HasText("Cooling (") || !tt.HasText(" left)") {
		t.Error("a cooling plan should say Plan cooling with the remaining time left")
	}

	unreported := gwPlanStore(time.Time{})
	for i := range unreported.gwPlans {
		if !unreported.gwPlans[i].Healthy {
			unreported.gwPlans[i].CooldownUntil = nil
		}
	}
	tt = gwFrame(t, unreported)
	if !tt.HasText("Unhealthy (cooldown time not reported)") {
		t.Error("a cooling plan without a reported end time should say the time is not reported")
	}
}

// LastError is historical and persistent: it must be labeled as the last
// cooldown reason, with its missing time and model said, and it may sit
// beside a plan that is not cooling.
func TestGatewayLastErrorIsLabeledHistoricalLastCooldownReason(t *testing.T) {
	tt := gwFrame(t, gwPlanStore(time.Now().Add(90*time.Second)))
	if !tt.HasText("Last cooldown reason (historical, time & model not reported): 429 rate limited") {
		t.Error("HistoricalLastError should be labeled as the historical last cooldown reason, with time and model said to be unreported")
	}
	if !tt.HasText("Ready") {
		t.Error("the labeled historical reason should still sit beside the plan that is not cooling")
	}
}

// A cooling plan's LastError is the current cooldown reason: it must be
// labeled as current, never as historical, and both labeled kinds can appear
// side by side exactly once each.
func TestGatewayCoolingPlanLabelsCurrentCooldownReason(t *testing.T) {
	tt := gwFrame(t, gwPlanStore(time.Now().Add(90*time.Second)))
	if !tt.HasText("Current cooldown reason: quota exhausted") {
		t.Error("a cooling plan's LastError should be labeled as the current cooldown reason")
	}
	current, historical := 0, 0
	for _, text := range tt.Texts() {
		switch {
		case strings.HasPrefix(text, "Current cooldown reason"):
			current++
		case strings.HasPrefix(text, "Last cooldown reason"):
			historical++
		}
	}
	if current != 1 || historical != 1 {
		t.Errorf("rendered %d current and %d historical reason lines, want 1 of each", current, historical)
	}
}

func TestGatewayPlansCardNotesModelCooldowns(t *testing.T) {
	tt := gwFrame(t, gwPlanStore(time.Now().Add(90*time.Second)))
	if !tt.HasText("model-level rate limits only cool the affected key and model") {
		t.Error("the plans card should explain the scope of model cooldowns")
	}
}

func TestGatewayFormatCooldownRemaining(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{45 * time.Second, "<1m"}, {time.Minute, "1m"}, {90 * time.Second, "2m"},
		{time.Hour, "1h"}, {time.Hour + 30*time.Minute, "1h30m"},
	} {
		if got := gwFormatCooldownRemaining(tc.d); got != tc.want {
			t.Errorf("gwFormatCooldownRemaining(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestGatewayKeyCooldowns(t *testing.T) {
	until := time.Now().Add(90 * time.Second)
	st := gwPlanStore(until)
	st.gwPlans = st.gwPlans[:1]
	st.gwPlans[0].KeyStates = []api.GatewayKeyHealth{
		{Ref: "first-key", Present: true, CooldownUntil: &until, LastError: "quota exhausted"},
		{Ref: "second-key", Present: true, Healthy: true, CoolingModels: []api.GatewayModelCooldown{
			{Model: "glm-5", Until: until, Reason: "rate limited (429)"},
		}},
	}
	tt := gwFrame(t, st)
	for _, want := range []string{"Ready", "first-key", "Cooling (2m left)", "quota exhausted", "second-key", "1 model cooling", "glm-5 (2m left)", "glm-5: rate limited (429)", "Disable"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestGatewayDisabledKey(t *testing.T) {
	st := gwPlanStore(time.Now().Add(time.Minute))
	until := time.Now().Add(time.Minute)
	st.gwPlans[0].KeyStates = []api.GatewayKeyHealth{{Ref: "disabled-key", Present: true, Disabled: true, CooldownUntil: &until}}
	tt := gwFrame(t, st)
	for _, want := range []string{"disabled-key", "Disabled", "Enable"} {
		if !tt.HasText(want) {
			t.Errorf("missing %q", want)
		}
	}
	if _, found := tt.Find("Reset cooldown for disabled-key"); found {
		t.Error("disabled key must not offer a cooldown reset")
	}
}

func TestGatewayKeyReasonsAreSanitized(t *testing.T) {
	st := gwPlanStore(time.Now().Add(time.Minute))
	unsafe := gwUnsafeReason()
	st.gwPlans[0].KeyStates = []api.GatewayKeyHealth{{
		Ref: "key", Present: true, Healthy: true, LastError: unsafe,
		CoolingModels: []api.GatewayModelCooldown{{Model: "glm-5", Reason: unsafe}},
	}}
	tt := gwFrame(t, st)
	count := 0
	for _, text := range tt.Texts() {
		if strings.Contains(text, gwUnclassifiedReason) {
			count++
		}
		if strings.Contains(text, "private response") || strings.Contains(text, "secret-token-value") || strings.Contains(text, "UPSTREAM-BODY-MARKER") {
			t.Errorf("unsafe reason rendered: %q", text)
		}
	}
	if count != 2 {
		t.Errorf("got %d sanitized reasons, want 2", count)
	}
}

// A gateway that is off answers with no plans: the card must call that
// unavailable, not claim an empty plan set. Only a fresh status answer may
// say the gateway is off, and an empty list on a gateway that is on still
// proves nothing about the config.
func TestGatewayPlansCardDistinguishesOffFromNoneConfigured(t *testing.T) {
	off := store{
		conn:          connConnected,
		gwStatusFetch: gwFresh,
		gwPlansFetch:  gwFresh,
		gwStatus:      api.GatewayStatusResponse{Enabled: false},
		// The off gateway answers the plans request with an empty list.
		gwPlans: []api.GatewayPlanStatus{},
	}
	if tt := gwFrame(t, off); !tt.HasText("Plans unavailable: the gateway is off") || tt.HasText("No plans reported in this answer") {
		t.Error("a disabled gateway should say plan state is unavailable, not comment on whether plans are configured")
	}

	none := store{
		conn:          connConnected,
		gwStatusFetch: gwFresh,
		gwPlansFetch:  gwFresh,
		gwStatus:      api.GatewayStatusResponse{Enabled: true},
		gwPlans:       []api.GatewayPlanStatus{},
	}
	tt := gwFrame(t, none)
	if !tt.HasText("No plans reported in this answer") || tt.HasText("Plans unavailable") {
		t.Error("an enabled gateway with an empty answer should report the empty answer, not that the gateway is off")
	}
	if !tt.HasText("does not prove none are configured") {
		t.Error("an empty plan answer must not be read as an empty plan config")
	}
	if !tt.HasText("~/.crabbro/gateway/plans/") {
		t.Error("the card should still name where plans live, without asserting that directory is empty")
	}
}

// gwUnsafeReason is shaped like an upstream body: an HTML dump with a private
// response, credential parameters, odd key prefixes, a fake API key, a Bearer
// token, an email, query tokens, newlines, and a large payload.
func gwUnsafeReason() string {
	return "<html><body>private response</body> sk-abc123456789012345 Bearer secret-token-value " +
		"user@example.com ?credential=example-secret xsk-example\n" +
		"https://upstream.example/v1/chat?api_key=leaked-token&key=secondary-leak " +
		strings.Repeat("<div>response dump</div>", 64) + "UPSTREAM-BODY-MARKER</body></html>"
}

// The UI boundary allows only the classifier's fixed summaries. A plan status
// answer carrying raw error text — current or historical — must render the
// fixed unclassified marker and never echo any body, credential, email, URL,
// or prompt fragment.
func TestGatewayPlansCardRejectsUnrecognizedLastErrorAtBoundary(t *testing.T) {
	st := gwPlanStore(time.Now().Add(90 * time.Second))
	st.gwPlans[0].HistoricalLastError = strings.Join([]string{
		"<body>private response</body>",
		"?credential=example-secret",
		"xsk-example",
		"sk-abc123456789012345",
		"Bearer secret-token-value",
		"user@example.com",
	}, " ")
	st.gwPlans[1].LastError = gwUnsafeReason()

	tt := gwFrame(t, st)
	wantHistorical := "Last cooldown reason (historical, time & model not reported): " + gwUnclassifiedReason
	wantCurrent := "Current cooldown reason: " + gwUnclassifiedReason
	current, historical := 0, 0
	for _, text := range tt.Texts() {
		for _, banned := range []string{
			"private response", "credential=example-secret", "xsk-example",
			"sk-abc123456789012345", "secret-token-value", "user@example.com",
			"api_key=leaked-token", "key=secondary-leak", "UPSTREAM-BODY-MARKER",
			"<html", "<body", "https://", "\n", "\r", "\t",
		} {
			if strings.Contains(text, banned) {
				t.Errorf("rendered text %q leaked %q", text, banned)
			}
		}
		for _, r := range text {
			if unicode.IsControl(r) {
				t.Errorf("rendered text %q contains control character %U", text, r)
			}
		}
		switch {
		case strings.HasPrefix(text, "Current cooldown reason"):
			current++
			if text != wantCurrent {
				t.Errorf("rendered current reason = %q, want %q", text, wantCurrent)
			}
			if n := utf8.RuneCountInString(text); n > 200 {
				t.Errorf("rendered current reason is %d runes, want a bounded display: %q", n, text)
			}
		case strings.HasPrefix(text, "Last cooldown reason"):
			historical++
			if text != wantHistorical {
				t.Errorf("rendered historical reason = %q, want %q", text, wantHistorical)
			}
			if n := utf8.RuneCountInString(text); n > 200 {
				t.Errorf("rendered historical reason is %d runes, want a bounded display: %q", n, text)
			}
		}
	}
	if current != 1 || historical != 1 {
		t.Errorf("rendered %d current and %d historical reason lines, want 1 of each", current, historical)
	}
}

// The UI allowlist is closed: every classified summary passes unchanged, and
// anything else becomes the same fixed marker as the router's.
func TestGatewaySafeReasonAllowsOnlyClassifiedSummaries(t *testing.T) {
	allowed := []string{
		"rate limited (429)",
		"quota exhausted",
		"quota exhausted (429)",
		"payment or quota required (402)",
		"upstream auth error (401)",
		"upstream permission denied (403)",
		"model or endpoint not found",
		"model or endpoint not found (404)",
		"model capability or endpoint unavailable",
		"context length exceeded",
		"upstream timeout",
		"transport error",
		"mid-stream drop",
		"upstream SSE error",
		"upstream SSE error (rate_limit)",
		"upstream SSE error (quota_exhausted)",
		"upstream SSE error (auth_error)",
		"429 rate limited",
		"insufficient balance",
		"upstream invalid request (400)",
		"upstream rejected request (418)",
		"upstream server error (502)",
	}
	for _, reason := range allowed {
		if got := gwSafeReason(reason); got != reason {
			t.Errorf("gwSafeReason(%q) = %q, want the classified summary unchanged", reason, got)
		}
	}
	for _, reason := range []string{
		"<body>private response</body>",
		"?credential=example-secret",
		"xsk-example",
		"rate limited (429) please retry",
		gwUnsafeReason(),
	} {
		if got := gwSafeReason(reason); got != gwUnclassifiedReason {
			t.Errorf("gwSafeReason(%q) = %q, want %q", reason, got, gwUnclassifiedReason)
		}
	}
	if got := gwSafeReason(" \n\t\x00 "); got != "" {
		t.Errorf("blank reason = %q, want empty", got)
	}
}

// A reason that sanitizes to nothing must not render an empty labeled line,
// on either the current or the historical field.
func TestGatewayPlansCardSkipsBlankLastError(t *testing.T) {
	st := gwPlanStore(time.Now().Add(90 * time.Second))
	for i := range st.gwPlans {
		st.gwPlans[i].LastError = " \n\t\x00 "
		st.gwPlans[i].HistoricalLastError = " \n\t\x00 "
	}
	tt := gwFrame(t, st)
	for _, text := range tt.Texts() {
		if strings.HasPrefix(text, "Current cooldown reason") || strings.HasPrefix(text, "Last cooldown reason") {
			t.Errorf("blank reasons should not render a reason line, got %q", text)
		}
	}
}

func TestGatewayRemoteQuotaSummary(t *testing.T) {
	st := gwPlanStore(time.Now().Add(time.Minute))
	usage := 25.0
	st.gwPlans[0].RemoteQuota = &api.RemoteQuotaJSON{Balance: "$17.65", UsagePct: &usage, ResetsRemaining: 2, Stale: true}
	tt := gwFrame(t, st)
	if !tt.HasText("Remote quota (stale) · $17.65 · 2 resets") || !tt.HasText("75%") {
		t.Fatal("remote quota summary missing")
	}
	if !tt.HasText("Refresh quotas") {
		t.Fatal("refresh action missing")
	}
}

// A window whose usage is not a percentage (a token pass reporting only its
// remaining credit) surfaces its sanitized note in the summary instead.
func TestGatewayRemoteQuotaSummaryShowsWindowNote(t *testing.T) {
	st := gwPlanStore(time.Now().Add(time.Minute))
	usage := 25.0
	st.gwPlans[0].RemoteQuota = &api.RemoteQuotaJSON{
		Balance:         "$17.66",
		UsagePct:        &usage,
		ResetsRemaining: 2,
		Windows:         []api.RemoteQuotaWindow{{Name: "Token Pass", Note: "$70.62 remaining"}},
	}
	tt := gwFrame(t, st)
	if !tt.HasText("Remote quota · $17.66 · Token Pass $70.62 remaining · 2 resets") {
		t.Fatal("remote quota summary should surface the token pass note")
	}
}

func TestGatewayExpiredCooldownErrorIsReportedAsStale(t *testing.T) {
	tt := gwFrame(t, gwPlanStore(time.Now().Add(-time.Minute)))
	if !tt.HasText("Last reported error (state not refreshed): quota exhausted") {
		t.Error("expired cooldown error should be labeled as last reported")
	}
	if tt.HasText("Current cooldown reason: quota exhausted") {
		t.Error("expired cooldown error must not be labeled current")
	}
}
