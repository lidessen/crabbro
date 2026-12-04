package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

const offloadOverviewRule = `version: 1
id: claude-offload
on:
  request:
    method: POST
    host: api.anthropic.com
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: claude-code-deepseek
`

func TestGatewayOffloadOverviewShowsGroupedTargets(t *testing.T) {
	script := strings.Replace(offloadOverviewRule, "        model: claude-code-deepseek", `        modelOverrides:
          - models: [fast, coding]
            target: fast-route
          - models: [review]
            target: plan/strong`, 1)
	got := describeGatewayOffloads([]api.Rule{{ID: "claude-offload", Enabled: true, Script: script}})
	if len(got) != 1 || strings.Join(got[0].targets, ",") != "fast-route,plan/strong" {
		t.Fatalf("unexpected grouped gateway targets: %+v", got)
	}
}

func TestGatewayOffloadOverview(t *testing.T) {
	at := time.Date(2026, time.December, 1, 12, 8, 34, 0, time.UTC)
	used := 68.0
	rules := []api.Rule{{ID: "claude-offload", Name: "Claude Code", Source: "file", Enabled: true, Script: offloadOverviewRule}}
	st := store{
		conn:          connConnected,
		status:        api.DaemonStatus{MITMEnabled: true},
		gwStatusFetch: gwFresh,
		gwStatus:      api.GatewayStatusResponse{Enabled: true},
		gwPlansFetch:  gwFresh,
		gwRoutesFetch: gwFresh,
		gwRoutes: []api.GatewayRouteStatus{{
			ID: "route-name", Enabled: true, Models: []string{"claude-code-deepseek"},
			Targets: []api.GatewayRouteTargetStatus{{Enabled: true, Plan: "deepseek-plan", Model: "deepseek-flash"}},
		}},
		gwPlans: []api.GatewayPlanStatus{
			{ID: "unrelated-plan", Enabled: true},
			{ID: "deepseek-plan", Enabled: true, Healthy: true, HasSecret: true, RemoteQuota: &api.RemoteQuotaJSON{Windows: []api.RemoteQuotaWindow{
				{Name: "5h", UsagePct: &used, Models: []string{"deepseek-flash"}},
			}}},
		},
	}
	st.applyOffloadInputs(rules, describeGatewayOffloads(rules), nil, []api.RequestSummary{
		{StartedAt: at.Format(time.RFC3339), Status: 502, OffloadAttempts: []api.OffloadAttempt{
			{RuleID: "claude-offload", Outcome: api.OffloadForwarded},
		}},
		{StartedAt: at.Add(time.Minute).Format(time.RFC3339), Status: 200, GatewayRoute: "route-name"},
	}, nil)
	a := newAppForTest(st, 1)
	a.gwSection = gwOverview
	tt := ui.NewTester(a.view, 900, 740)
	tt.Frame()
	for _, label := range []string{
		"Offload", "Claude Code", "Disable rule", "POST api.anthropic.com/v1/messages → claude-code-deepseek",
		"Last captured hit · " + at.Local().Format("Jan 2, 15:04:05") + " · Gateway HTTP 502",
		"deepseek-plan · Provider quota · 32% left (5h) · deepseek-flash", "View plan",
		"Claude subscription", "Refresh Claude usage", "Refresh to check the local Claude Code subscription.",
	} {
		if !tt.HasText(label) {
			t.Errorf("overview is missing %q", label)
		}
	}
	a.claudeSubscription.complete(claudeSubscriptionSnapshot{
		plan:    "Pro",
		readAt:  at,
		windows: []claudeSubscriptionWindow{{name: "Weekly", used: 41.5}},
	}, nil)
	a.claudeSubscription.complete(claudeSubscriptionSnapshot{}, errors.New("Claude usage unavailable"))
	tt.Frame()
	for _, label := range []string{
		"Claude subscription · Pro", "Weekly · 41.5% used", "Last checked " + at.Local().Format("Jan 2, 15:04:05") + " · Stale",
		"Claude usage unavailable",
	} {
		if !tt.HasText(label) {
			t.Errorf("overview is missing stale subscription state %q", label)
		}
	}
	usageReadAt := time.Now().UTC()
	a.claudeSubscription.complete(claudeSubscriptionSnapshot{
		plan:    "Enterprise",
		readAt:  usageReadAt,
		credits: &claudeSubscriptionCredits{spentCents: 725, limitCents: 12500, currency: "USD"},
	}, nil)
	tt.Frame()
	reset := time.Date(usageReadAt.Year(), usageReadAt.Month()+1, 1, 0, 0, 0, 0, time.UTC).Local().Format("Jan 2, 2006 15:04")
	if !tt.HasText("Usage credits · $7.25 / $125.00 spent · 6% used · Expected reset "+reset) ||
		tt.HasText("Claude Code reported no 5-hour or weekly quota windows.") {
		t.Fatal("a credits-only Enterprise snapshot should show its spend limit")
	}
	if err := tt.Click("View plan"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	first, firstOK := tt.Find("deepseek-plan")
	second, secondOK := tt.Find("unrelated-plan")
	if a.gwSection != gwPlans || !firstOK || !secondOK || first.Y > second.Y || (first.Y == second.Y && first.X > second.X) {
		t.Fatal("quota link should open Plans & Quotas with the target plan first")
	}
}

func TestGatewayOffloadToggleUsesRuleEndpoint(t *testing.T) {
	var body api.ToggleRuleRequest
	received := make(chan api.ToggleRuleRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/rules/claude-offload/toggle" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- body
		_ = json.NewEncoder(w).Encode(api.Rule{ID: "claude-offload", Enabled: body.Enabled})
	}))
	defer server.Close()

	rules := []api.Rule{{ID: "claude-offload", Enabled: true, Script: offloadOverviewRule}}
	st := store{conn: connConnected}
	st.applyOffloadInputs(rules, describeGatewayOffloads(rules), nil, nil, nil)
	a := newAppForTest(st, 1)
	a.c = client.New(client.Options{BaseURL: server.URL})
	a.gwSection = gwOverview
	tt := ui.NewTester(a.view, 900, 740)
	tt.Frame()
	if err := tt.Click("Disable rule"); err != nil {
		t.Fatal(err)
	}
	select {
	case update := <-received:
		if update.Enabled {
			t.Fatal("disable should send enabled=false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disable did not call the rule endpoint")
	}
}

func TestGatewayOffloadQuotaAndEvidenceStates(t *testing.T) {
	at := time.Now()
	hit := gatewayOffloadHit{at: at, status: 200, outcome: api.OffloadFallback}
	if label := offloadHitLabel(gwFresh, hit, time.Time{}); !strings.HasSuffix(label, "Offload fallback") {
		t.Fatalf("fallback label = %q", label)
	}
	if label := offloadHitLabel(gwFresh, hit, at.Add(time.Second)); label != "No offload hit in recent captures" {
		t.Fatalf("receipt for an earlier rule incarnation = %q", label)
	}
	if label := offloadHitLabel(gwStale, gatewayOffloadHit{}, at); label != "Recent captures unavailable" {
		t.Fatalf("failed request-list refresh = %q", label)
	}
	used := 99.0
	plan := gatewayOffloadPlan{
		models: []string{"deepseek-flash"},
		plan: api.GatewayPlanStatus{
			ID: "deepseek-plan",
			RemoteQuota: &api.RemoteQuotaJSON{Stale: true, Windows: []api.RemoteQuotaWindow{
				{Models: []string{"unrelated-model"}, UsagePct: &used},
			}},
			Windows: []api.GatewayWindowUsage{{RemainingRatio: 0.4}},
		},
	}
	if label := offloadQuotaLabel(plan, false); label != "deepseek-plan · Local limit · 40% left" {
		t.Fatalf("unrelated remote quota should not hide the local limit: %q", label)
	}
}

func TestGatewayOffloadRouteIDMatchesPlan(t *testing.T) {
	st := store{gwPlansFetch: gwFresh, gwRoutesFetch: gwFresh,
		gwRoutes: []api.GatewayRouteStatus{{ID: "coding-main", Enabled: true, Models: []string{"other"}, Targets: []api.GatewayRouteTargetStatus{{Enabled: true, Plan: "plan", Model: "model"}}}},
		gwPlans:  []api.GatewayPlanStatus{{ID: "plan"}},
	}
	plans := configuredOffloadPlans(st, []string{"coding-main"})
	if len(plans) != 1 || plans[0].plan.ID != "plan" || len(plans[0].models) != 1 || plans[0].models[0] != "model" {
		t.Fatalf("route ID did not resolve its plan: %+v", plans)
	}
}

func TestGatewayOffloadEmptySetup(t *testing.T) {
	a := newAppForTest(store{conn: connConnected, rulesFetch: gwFresh}, 1)
	a.gwSection = gwOverview
	tt := ui.NewTester(a.view, 900, 740)
	tt.Frame()
	for _, label := range []string{"No gateway offload rules reported", "Open Rules", "crabbro rules create examples/rules/claude-code-offload.yaml --name claude-code-offload --priority 100", "Install Claude Code proxy"} {
		if !tt.HasText(label) {
			t.Errorf("missing %q", label)
		}
	}
	if tt.HasText("Update Claude Code proxy") || tt.HasText("Uninstall") {
		t.Error("fresh state showed installed actions")
	}
	if err := tt.Click("Open Rules"); err != nil {
		t.Fatal(err)
	}
	if a.page != pageRules {
		t.Fatal("Open Rules did not navigate")
	}
}

func TestGatewayOffloadReadinessAndClaudeStatus(t *testing.T) {
	rules := []api.Rule{{ID: "offload", Enabled: true, Script: offloadOverviewRule}}
	st := store{conn: connConnected, rulesFetch: gwFresh, rules: rules, offloadRules: describeGatewayOffloads(rules), gwStatusFetch: gwFresh, gwStatus: api.GatewayStatusResponse{Enabled: true}, mitmKnown: true, claudeCfgKnown: true}
	st.claudeCfg.Detail = "Claude Code CA bundle is missing"
	st.claudeCfg.Installed = true
	a := newAppForTest(st, 1)
	a.gwSection = gwOverview
	tt := ui.NewTester(a.view, 900, 740)
	tt.Frame()
	for _, label := range []string{"HTTPS interception is off", "Enable HTTPS interception", "Claude Code CA bundle is missing", "Update Claude Code proxy", "Uninstall"} {
		if !tt.HasText(label) {
			t.Errorf("missing %q", label)
		}
	}
	if tt.HasText("Install Claude Code proxy") {
		t.Error("installed state showed install")
	}
	a.st.status.MITMEnabled = true
	a.st.claudeCfg.Configured = true
	a.st.claudeCfg.ProxyURL = "http://127.0.0.1:23880"
	tt.Frame()
	for _, label := range []string{"HTTPS interception does not allow api.anthropic.com", "Claude Code proxy configured (http://127.0.0.1:23880)", "Update Claude Code proxy", "Uninstall"} {
		if !tt.HasText(label) {
			t.Errorf("missing %q", label)
		}
	}
	if tt.HasText("Claude Code CA bundle is missing") {
		t.Error("configured status showed stale detail")
	}
}

func TestGatewayOffloadEditRuleSelectsRule(t *testing.T) {
	rules := []api.Rule{{ID: "other"}, {ID: "offload", Enabled: true, Script: offloadOverviewRule}}
	st := store{conn: connConnected, rulesFetch: gwFresh, rules: rules, offloadRules: describeGatewayOffloads(rules)}
	a := newAppForTest(st, 1)
	a.c = client.New(client.Options{BaseURL: "http://127.0.0.1:1"})
	a.gwSection = gwOverview
	tt := ui.NewTester(a.view, 900, 740)
	tt.Frame()
	if err := tt.Click("Edit rule"); err != nil {
		t.Fatal(err)
	}
	if a.page != pageRules || a.ruleSel != 1 {
		t.Fatalf("page = %q, selected = %d", a.page, a.ruleSel)
	}
}

func TestPlanManagedOffloadActions(t *testing.T) {
	for _, tc := range []struct {
		source      string
		enabled     bool
		tag, action string
	}{
		{"gateway-plan", true, "Managed by plan", ""},
		{"gateway-plan", false, "Managed by plan", ""},
		{"file", true, "", "Disable rule"},
		{"file", false, "", "Enable rule"},
		{"", true, "", "Disable rule"},
	} {
		t.Run(tc.source+fmt.Sprint(tc.enabled), func(t *testing.T) {
			rules := []api.Rule{{ID: "test", Source: tc.source, Enabled: tc.enabled, Script: offloadOverviewRule}}
			described := describeGatewayOffloads(rules)
			if len(described) != 1 || described[0].source != tc.source {
				t.Fatalf("source: %+v", described)
			}
			st := store{conn: connConnected, rulesFetch: gwFresh, rules: rules}
			a := newAppForTest(st, 1)
			view := ui.NewTester(func(c *ui.Context) {
				p := applyPal(c)
				a.pal = p
				a.gwOffloadRow(c, p, st, described[0], gatewayOffloadHit{})
			}, 1000, 400)
			view.Frame()
			if tc.tag != "" && !view.HasText(tc.tag) {
				t.Errorf("missing %q", tc.tag)
			}
			if tc.action != "" && (!view.HasText(tc.action) || !view.HasText("Edit rule")) {
				t.Error("missing actions")
			}
			if tc.source == "gateway-plan" {
				for _, label := range []string{"Edit rule", "Enable rule", "Disable rule"} {
					if view.HasText(label) {
						t.Errorf("unexpected %q", label)
					}
				}
			}
		})
	}
}
