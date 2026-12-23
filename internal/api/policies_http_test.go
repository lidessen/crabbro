package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

type testAttrs map[string]any

func (m testAttrs) Lookup(field string) (any, bool) {
	v, ok := m[field]
	return v, ok
}

func TestGatewayPoliciesConfigLifecycleAndUsageEndpoint(t *testing.T) {
	s := testMITMServer(t)
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir(), ListenAddr: "127.0.0.1:0"}, secret.New(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	s.SetGateway(gw)

	policies := `version: 1
policies:
  - id: per-model
    match:
      - {field: model, op: exact, value: m1}
    group_by: [model]
    limit: {metric: requests, amount: 5, window: 1m, action: reject}
`
	body := `{"version":1,"policies":[{"id":"bad","limit":{"metric":"requests","amount":1,"window":"1m","action":"reject"},"unknown":true}]}`
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-policies&id=policies", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("draft invalid policy body status = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/config/validate?kind=gateway-policies&id=policies", nil))
	var validation struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &validation); err != nil || validation.OK {
		t.Fatalf("invalid policy should fail validation: %s", w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/discard?kind=gateway-policies&id=policies", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("discard policy draft status = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-policies&id=policies", strings.NewReader(policies)))
	if w.Code != http.StatusOK {
		t.Fatalf("draft policies status = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/commit?kind=gateway-policies&id=policies", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("commit policies status = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/config/status?kind=gateway", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"gateway-policies"`) {
		t.Fatalf("status missing policies entry: %d %s", w.Code, w.Body.String())
	}

	// Generate abstract usage through the live engine.
	adm := gw.Policy.PreCheck(context.Background(), gw.Config.Snapshot().Policies, testAttrs{"model": "m1"})
	if !adm.Allowed {
		t.Fatalf("pre-check rejected: %+v", adm)
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/policies/usage", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET policy usage status = %d: %s", w.Code, w.Body.String())
	}
	var resp shared.GatewayPolicyUsageResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Buckets) != 1 {
		t.Fatalf("unexpected policy usage buckets: %+v", resp.Buckets)
	}
	b := resp.Buckets[0]
	if b.PolicyID != "per-model" || b.BucketKey != `model="m1"` || b.Used != 1 || b.Limit != 5 ||
		b.EffectiveLimit != 5 || b.Metric != "requests" || b.Status != "ok" {
		t.Fatalf("unexpected policy usage bucket: %+v", b)
	}

	// Non-GET methods are rejected.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/gateway/policies/usage", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST policy usage status = %d", w.Code)
	}

	// Without a gateway the endpoint still returns an empty typed response.
	s.SetGateway(nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/policies/usage", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"buckets":[]`) {
		t.Fatalf("empty policy usage response: %d %s", w.Code, w.Body.String())
	}
	if gw.Config == nil || gw.Config.Snapshot().Policies.Lookup("per-model") == nil || config.KindPolicy == "" {
		t.Fatal("policy config not retained in gateway snapshot")
	}
}
