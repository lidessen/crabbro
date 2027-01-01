package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
)

const familyChatBody = `{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`

func familyExecutorFixture(t *testing.T, upstreams ...*testUpstream) (*Executor, *config.Snapshot) {
	t.Helper()
	exec, snap := newExecutorFixture(t, upstreams...)
	families := []string{"anthropic", "openai", "glm", "moonshot"}
	for i, tgt := range snap.Routes[0].Targets {
		family := families[i%len(families)]
		snap.Plans[tgt.Plan].Models[tgt.Model].ModelFamily = family
	}
	return exec, snap
}

func serveAnthropicRequest(t *testing.T, exec *Executor, snap *config.Snapshot, model string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(familyChatBody))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: model,
	}, []byte(familyChatBody))
	return rec
}

func TestFamilyHeadersStrippedUpstreamAndServedFamilyEmitted(t *testing.T) {
	upstreamHeaders := make(chan http.Header, 1)
	okUp := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		upstreamHeaders <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicOK))
	})
	failUp := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("excluded target was dispatched upstream")
		w.WriteHeader(http.StatusInternalServerError)
	})
	exec, snap := familyExecutorFixture(t, failUp, okUp)

	rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
		"X-Crabbro-Only-Families":    "openai",
		"X-Crabbro-Exclude-Families": "anthropic",
		"X-Crabbro-Session":          "sess-family-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if failUp.hits.Load() != 0 || okUp.hits.Load() != 1 {
		t.Fatalf("upstream hits fail=%d ok=%d, want 0/1", failUp.hits.Load(), okUp.hits.Load())
	}
	if got := rec.Header().Get("X-Crabbro-Family"); got != "openai" {
		t.Fatalf("X-Crabbro-Family = %q, want openai", got)
	}
	if got := rec.Header().Get("X-Crabbro-Model"); got != "claude-1" {
		t.Fatalf("X-Crabbro-Model = %q, want claude-1", got)
	}
	if got := rec.Header().Get("X-Crabbro-Route"); got != "coding" {
		t.Fatalf("X-Crabbro-Route = %q, want coding", got)
	}
	if got := rec.Header().Get("X-Crabbro-Plan"); got != "plan-1" {
		t.Fatalf("X-Crabbro-Plan = %q, want plan-1", got)
	}
	upHdr := <-upstreamHeaders
	for _, name := range []string{"X-Crabbro-Only-Families", "X-Crabbro-Exclude-Families", "X-Crabbro-Session"} {
		if got := upHdr.Get(name); got != "" {
			t.Fatalf("request header %s leaked upstream: %q", name, got)
		}
	}
	summary, ok := exec.Router.ServedFamilies.Get("sess-family-1")
	if !ok || len(summary.ServedFamilies) != 1 || summary.ServedFamilies[0] != "openai" || summary.RequestCount != 1 {
		t.Fatalf("served families = %+v ok=%v", summary, ok)
	}
}

func TestFamilyHeaderSpoofStrippedWhenFamilyEmpty(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Crabbro-Family", "spoofed")
		_, _ = w.Write([]byte(anthropicOK))
	})
	exec, snap := familyExecutorFixture(t, up)
	snap.Plans["plan-0"].Models["claude-0"].ModelFamily = ""
	rec := serveAnthropicRequest(t, exec, snap, "coding-main", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Crabbro-Family"); got != "" {
		t.Fatalf("X-Crabbro-Family = %q, want empty (upstream spoof must be stripped)", got)
	}

	// A valid served family overwrites any upstream-supplied value.
	snap.Plans["plan-0"].Models["claude-0"].ModelFamily = "anthropic"
	rec = serveAnthropicRequest(t, exec, snap, "coding-main", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Crabbro-Family"); got != "anthropic" {
		t.Fatalf("X-Crabbro-Family = %q, want anthropic", got)
	}
}

func TestFamilyConstraintErrorEnvelopeSeparation(t *testing.T) {
	up := newSubtestUpstream(t)
	exec, snap := familyExecutorFixture(t, up)

	t.Run("malformed header is 400 and not dispatched", func(t *testing.T) {
		before := up.hits.Load()
		rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
			"X-Crabbro-Only-Families": "OpenAI",
		})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_family_constraint") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if up.hits.Load() != before {
			t.Fatal("malformed family header reached upstream")
		}
	})

	t.Run("self-contradictory headers are 400", func(t *testing.T) {
		rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
			"X-Crabbro-Only-Families":    "anthropic",
			"X-Crabbro-Exclude-Families": "anthropic,openai",
		})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_family_constraint") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("unsatisfiable valid constraint is 422 anthropic envelope", func(t *testing.T) {
		before := up.hits.Load()
		rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
			"X-Crabbro-Only-Families": "google",
		})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "family_constraint_unsatisfiable") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Type  string `json:"type"`
			Error struct {
				Type string `json:"type"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload.Type != "error" || payload.Error.Type != "family_constraint_unsatisfiable" {
			t.Fatalf("anthropic envelope = %s err=%v", rec.Body.String(), err)
		}
		if up.hits.Load() != before {
			t.Fatal("unsatisfiable constraint reached upstream")
		}
	})

	t.Run("unknown target family fails closed 422", func(t *testing.T) {
		snap.Plans["plan-0"].Models["claude-0"].ModelFamily = ""
		rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
			"X-Crabbro-Only-Families": "anthropic",
		})
		snap.Plans["plan-0"].Models["claude-0"].ModelFamily = "anthropic"
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "family_constraint_unsatisfiable") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestFamilyConstraintOpenAIEnvelope422(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unsatisfiable OpenAI request reached upstream")
		w.WriteHeader(http.StatusInternalServerError)
	})
	exec, snap := newResponsesExecutorFixture(t, up)
	families := []string{"anthropic", "openai"}
	for i, tgt := range snap.Routes[0].Targets {
		snap.Plans[tgt.Plan].Models[tgt.Model].ModelFamily = families[i]
	}
	body := `{"model":"coding-main","input":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Crabbro-Only-Families", "google")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIResponses,
		Family:         config.FamilyGenerative,
		Action:         "responses",
		RequestedModel: "coding-main",
	}, []byte(body))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload.Error.Code != "family_constraint_unsatisfiable" || payload.Error.Type != "family_constraint_unsatisfiable" {
		t.Fatalf("openai envelope = %s err=%v", rec.Body.String(), err)
	}
}

func TestFamilyConstraint429RetryAfterScopedToEligibleSubset(t *testing.T) {
	up := newSubtestUpstream(t)
	exec, snap := familyExecutorFixture(t, up)
	now := time.Now().UTC()
	// Excluded family cools for 10s; eligible family cools for 90s.
	exec.Router.Health.EnterKeyModelCooldown("plan-1", "plan-1", "claude-1", "rate limited (429)", 10*time.Second, now)
	exec.Router.Health.EnterKeyModelCooldown("plan-0", "plan-0", "claude-0", "rate limited (429)", 90*time.Second, now)

	rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
		"X-Crabbro-Only-Families": "anthropic",
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || secs < 80 || secs > 90 {
		t.Fatalf("Retry-After = %q (err=%v), want 80..90 from eligible subset", rec.Header().Get("Retry-After"), err)
	}
	if up.hits.Load() != 0 {
		t.Fatal("rate-limited family reached upstream")
	}
}

func TestFamilyConstraintTransientCooldownIs503(t *testing.T) {
	up := newSubtestUpstream(t)
	exec, snap := familyExecutorFixture(t, up)
	now := time.Now().UTC()
	exec.Router.Health.EnterModelCooldown("plan-0", "claude-0", "upstream server error (502)", 30*time.Second, now)

	rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
		"X-Crabbro-Only-Families": "anthropic",
	})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "upstream_unavailable") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if up.hits.Load() != 0 {
		t.Fatal("cooldown family reached upstream")
	}
}

func TestPreDispatchCooldownScopedToSelectedFamily(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reason     string
		wantStatus int
		wantBody   string
	}{
		{"rate limit 429", "rate limited (429)", http.StatusTooManyRequests, "rate_limit"},
		{"transient 503", "transport error", http.StatusServiceUnavailable, "upstream_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newSubtestUpstream(t)
			exec, snap := familyExecutorFixture(t, up)
			realNow := time.Now().UTC()
			exec.Router.Now = func() time.Time { return realNow.Add(2 * time.Minute) }
			// Router sees this cooldown as expired, then the executor enters
			// dispatch with a real-time active cooldown and zero attempts.
			exec.Router.Health.EnterKeyModelCooldown("plan-0", "plan-0", "claude-0", tc.reason, 45*time.Second, realNow)

			rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
				"X-Crabbro-Only-Families": "anthropic",
			})
			if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("status=%d body=%s, want %d containing %q", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
			}
			if tc.wantStatus == http.StatusTooManyRequests {
				secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
				if err != nil || secs < 35 || secs > 45 {
					t.Fatalf("Retry-After=%q err=%v, want 35..45", rec.Header().Get("Retry-After"), err)
				}
			}
			if up.hits.Load() != 0 {
				t.Fatal("pre-dispatch cooling candidate reached upstream")
			}
		})
	}
}

func TestFamilyConstraintPreCommitFailoverDoesNotLeak(t *testing.T) {
	bad := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"bad gateway"}`))
	})
	excluded := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("excluded family was used as failover")
		w.WriteHeader(http.StatusInternalServerError)
	})
	good := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicOK))
	})
	exec, snap := familyExecutorFixture(t, bad, excluded, good)

	rec := serveAnthropicRequest(t, exec, snap, "coding-main", map[string]string{
		"X-Crabbro-Exclude-Families": "openai",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if bad.hits.Load() != 1 || excluded.hits.Load() != 0 || good.hits.Load() != 1 {
		t.Fatalf("hits bad=%d excluded=%d good=%d, want 1/0/1", bad.hits.Load(), excluded.hits.Load(), good.hits.Load())
	}
	if got := rec.Header().Get("X-Crabbro-Family"); got != "glm" {
		t.Fatalf("X-Crabbro-Family = %q, want glm", got)
	}
}

func TestFamilyConstraintBackgroundVirtualModel(t *testing.T) {
	up0 := newSubtestUpstream(t)
	up1 := newSubtestUpstream(t)
	exec, snap := familyExecutorFixture(t, up0, up1)
	rec := serveAnthropicRequest(t, exec, snap, "coding-main:background", map[string]string{
		"X-Crabbro-Only-Families": "openai",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Crabbro-Plan"); got != "plan-1" {
		t.Fatalf("background family selection plan = %q, want plan-1", got)
	}
}

func newSubtestUpstream(t *testing.T) *testUpstream {
	t.Helper()
	return newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(anthropicOK))
	})
}
