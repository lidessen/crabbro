package executor

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
)

type quotaSnapshots map[string]*quota.RemoteQuota

func (q quotaSnapshots) Get(id string) (*quota.RemoteQuota, bool) {
	v, ok := q[id]
	return v, ok
}

func TestQuotaFailureIsolatesLoginAcrossRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, body, kind string
		fallback         string
	}{
		{"credits", `{"error":{"message":"Insufficient credits"}}`, ErrKindQuotaExhausted, "claude-1"},
		{"rate limit", `{"error":{"message":"Requests per minute quota exceeded"}}`, ErrKindRateLimit, "sibling"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Both logins are with the same provider. Only the failed login
			// shares a credit pool across the two models and routes.
			e, snap := vendorFixture(t, "fixture", "fixture")
			plan := snap.Plans["plan-0"]
			plan.Models["sibling"] = plan.Models["claude-0"]
			route := snap.Routes[0]
			sibling := config.Target{Plan: plan.ID, Model: "sibling", Priority: 2}
			route.Targets = slices.Insert(route.Targets, 1, sibling)
			route.Targets[2].Priority = 3
			otherRoute := *route
			otherRoute.ID = "other-workers"
			otherRoute.Match = config.RouteMatch{Models: []string{"other-workers"}}
			otherRoute.Targets = []config.Target{sibling, route.Targets[2]}
			snap.Routes = append(snap.Routes, &otherRoute)

			used := 12.0
			e.Router.Quotas = quotaSnapshots{plan.ID + "/" + plan.CredentialRef(): {Balance: "0.07 credits", UsagePct: &used}}
			preview := func(model string) shared.GatewayPreviewResponse {
				t.Helper()
				p := e.Router.Preview(t.Context(), snap, shared.GatewayPreviewRequest{Model: model})
				if p.Error != "" || p.Decision == nil {
					t.Fatalf("preview: %+v", p)
				}
				return p
			}
			if p := preview("coding-main"); len(p.Decision.Candidates) != 3 || !p.Decision.Candidates[0].Eligible || p.Decision.Candidates[0].Model != "claude-0" {
				t.Fatalf("small positive balance must not preemptively isolate the login: %+v", p.Decision.Candidates)
			}

			e.Ledger = openTestLedger(t)
			var hits []string
			reject := true
			e.roundTrip = func(r *http.Request) (*http.Response, error) {
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				hits = append(hits, body.Model)
				if reject && (body.Model == "claude-0" || (tc.kind == ErrKindQuotaExhausted && body.Model == "sibling")) {
					resp := vendorResponse(http.StatusTooManyRequests, tc.body)
					resp.Header.Set("Retry-After", "90")
					return resp, nil
				}
				return vendorResponse(http.StatusOK, anthropicOK), nil
			}
			serve := func(model string, want ...string) {
				t.Helper()
				hits = nil
				rec := serveAnthropicAs(t, e, snap, model, userTurn)
				if rec.Code != http.StatusOK || !slices.Equal(hits, want) {
					t.Fatalf("status=%d attempts=%v want=%v body=%s", rec.Code, hits, want, rec.Body)
				}
			}
			// The affected sibling must not consume either of the two attempts.
			serve("coding-main", "claude-0", tc.fallback)
			rows := readUsageLedgerRows(t, e.Ledger)
			if len(rows) != 2 || rows[0].errorKind != tc.kind || rows[0].status != http.StatusTooManyRequests || !rows[1].isRetry {
				t.Fatalf("ledger: %+v", rows)
			}
			if tc.kind == ErrKindRateLimit {
				h := e.Router.Health
				now := time.Now()
				ref := plan.CredentialRef()
				if h.IsQuotaBlocked(plan.ID, ref) || !h.IsKeyModelCooling(plan.ID, ref, "claude-0", now.Add(time.Minute)) || h.IsKeyModelCooling(plan.ID, ref, "claude-0", now.Add(90*time.Second)) {
					t.Fatal("transient failure should honor Retry-After without isolating the login")
				}
				serve("other-workers", "sibling")
				return
			}

			for _, model := range []string{"coding-main", "other-workers"} {
				for _, c := range preview(model).Decision.Candidates {
					if c.Plan == plan.ID && (c.Eligible || c.RejectReason != "quota exhausted") {
						t.Fatalf("%s: exhausted candidate remains available: %+v", model, c)
					}
				}
			}
			serve("other-workers", "claude-1")

			// After replenishment the operator can clear the login isolation.
			reject = false
			e.Router.Health.ResetKeyCooldown(plan.ID, plan.CredentialRef(), "")
			serve("other-workers", "sibling")
		})
	}
}

func TestQuotaFailureDoesNotReplayAfterImmediateReset(t *testing.T) {
	e, snap := vendorFixture(t, "fixture", "fixture")
	plan := snap.Plans["plan-0"]
	plan.Models["sibling"] = plan.Models["claude-0"]
	route := snap.Routes[0]
	route.Targets = slices.Insert(route.Targets, 1, config.Target{Plan: plan.ID, Model: "sibling", Priority: 1})
	e.AutoResetSignal = func(id string) { e.Router.Health.ResetCooldown(id) }
	var hits []string
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hits = append(hits, r.URL.Host)
		if len(hits) == 1 {
			return vendorResponse(http.StatusPaymentRequired, `{}`), nil
		}
		return vendorResponse(http.StatusOK, anthropicOK), nil
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if rec.Code != http.StatusOK || !slices.Equal(hits, []string{"origin-0.example", "origin-1.example"}) {
		t.Fatalf("status=%d attempts=%v body=%s", rec.Code, hits, rec.Body)
	}
}
