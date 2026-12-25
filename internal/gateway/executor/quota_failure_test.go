package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
		{"daily quota exhausted", `{"error":{"message":"Daily quota exhausted"}}`, ErrKindRateLimit, "sibling"},
		{"quota exceeded", `{"error":{"message":"quota exceeded"}}`, ErrKindRateLimit, "sibling"},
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
				if h.IsQuotaBlocked(plan.ID, ref) || !h.IsKeyModelCooling(plan.ID, ref, "claude-0", now.Add(89*time.Second)) || h.IsKeyModelCooling(plan.ID, ref, "claude-0", now.Add(91*time.Second)) {
					t.Fatal("transient failure should honor Retry-After without isolating the login")
				}
				assertPreviewCandidateEligible(t, e, snap, "coding-main", plan.ID, "claude-0", now.Add(91*time.Second))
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

			// After replenishment the operator can clear the login isolation
			// with a credential-scoped reset.
			reject = false
			e.Router.Health.ResetKeyCooldown(plan.ID, plan.CredentialRef(), "")
			serve("other-workers", "sibling")

			// Re-exhaust the login, then verify a plan-level reset also reopens it.
			reject = true
			serve("other-workers", "sibling", "claude-1")
			if !e.Router.Health.IsQuotaBlocked(plan.ID, plan.CredentialRef()) {
				t.Fatal("second explicit depletion did not isolate the login")
			}
			reject = false
			e.Router.Health.ResetCooldown(plan.ID)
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

func assertPreviewCandidateEligible(t *testing.T, e *Executor, snap *config.Snapshot, requestedModel, planID, targetModel string, at time.Time) {
	t.Helper()
	oldNow := e.Router.Now
	e.Router.Now = func() time.Time { return at }
	defer func() { e.Router.Now = oldNow }()
	p := e.Router.Preview(context.Background(), snap, shared.GatewayPreviewRequest{Model: requestedModel})
	if p.Error != "" || p.Decision == nil {
		t.Fatalf("preview: %+v", p)
	}
	for _, c := range p.Decision.Candidates {
		if c.Plan == planID && c.Model == targetModel {
			if !c.Eligible {
				t.Fatalf("candidate %s/%s did not recover after Retry-After window: %+v", planID, targetModel, c)
			}
			return
		}
	}
	t.Fatalf("candidate %s/%s missing from preview: %+v", planID, targetModel, p.Decision.Candidates)
}

func TestFirstFrameSSETemporaryLimitHonorsRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
	}{
		{"rate_limit_error", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n"},
		{"quota window", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"quota\",\"message\":\"quota exceeded\"}}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Retry-After", "90")
				fmt.Fprint(w, tc.frame)
			})
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"usage\":{\"input_tokens\":9,\"output_tokens\":0}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":6}}\n\n")
			})
			exec, snap := newExecutorFixture(t, first, second)
			st := openTestLedger(t)
			exec.Ledger = st
			rec := httptest.NewRecorder()
			serveAnthropicStream(exec, snap, t.Context(), rec)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			rows := readUsageLedgerRows(t, st)
			if len(rows) != 2 || rows[0].status != http.StatusTooManyRequests || rows[0].errorKind != ErrKindRateLimit || rows[1].status != http.StatusOK {
				t.Fatalf("ledger rows: %+v", rows)
			}
			now := time.Now()
			h := exec.Router.Health
			ref := snap.Plans["plan-0"].CredentialRef()
			if h.IsQuotaBlocked("plan-0", ref) {
				t.Fatal("transient SSE quota limit must not isolate the login")
			}
			if !h.IsKeyModelCooling("plan-0", ref, "claude-0", now.Add(89*time.Second)) || h.IsKeyModelCooling("plan-0", ref, "claude-0", now.Add(91*time.Second)) {
				t.Fatal("first-frame SSE limit did not honor Retry-After: 90")
			}
			assertPreviewCandidateEligible(t, exec, snap, "coding-main", "plan-0", "claude-0", now.Add(91*time.Second))
		})
	}
}

func TestCommittedSSETemporaryLimitHonorsRetryAfterWithoutReplay(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
	}{
		{"rate_limit_error", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n"},
		{"quota window", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"quota\",\"message\":\"quota exceeded\"}}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Retry-After", "90")
				fmt.Fprint(w, anthropicStreamUsage+anthropicStreamText+tc.frame)
			})
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, anthropicStreamUsage+anthropicStreamText)
			})
			exec, snap := newExecutorFixture(t, first, second)
			st := openTestLedger(t)
			exec.Ledger = st
			rec := httptest.NewRecorder()
			serveAnthropicStream(exec, snap, t.Context(), rec)
			if rec.Code != http.StatusOK || first.hits.Load() != 1 || second.hits.Load() != 0 {
				t.Fatalf("status=%d first hits=%d second hits=%d body=%s", rec.Code, first.hits.Load(), second.hits.Load(), rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"type":"error"`) {
				t.Fatalf("committed stream lost upstream error frame: %s", rec.Body.String())
			}
			rows := readUsageLedgerRows(t, st)
			if len(rows) != 1 || rows[0].status != http.StatusTooManyRequests || rows[0].errorKind != ErrKindRateLimit || rows[0].isRetry {
				t.Fatalf("ledger rows: %+v", rows)
			}
			now := time.Now()
			h := exec.Router.Health
			ref := snap.Plans["plan-0"].CredentialRef()
			if h.IsQuotaBlocked("plan-0", ref) {
				t.Fatal("transient committed SSE quota limit must not isolate the login")
			}
			if !h.IsKeyModelCooling("plan-0", ref, "claude-0", now.Add(89*time.Second)) || h.IsKeyModelCooling("plan-0", ref, "claude-0", now.Add(91*time.Second)) {
				t.Fatal("committed SSE limit did not honor Retry-After: 90")
			}
			assertPreviewCandidateEligible(t, exec, snap, "coding-main", "plan-0", "claude-0", now.Add(91*time.Second))
		})
	}
}
