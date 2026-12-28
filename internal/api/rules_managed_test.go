package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestManagedGatewayPlanRulesRejectedByHTTPAPI(t *testing.T) {
	store := rule.NewRuleStore()
	if err := store.SyncManagedRules("gateway-plan", []*shared.Rule{
		{ID: "plan-demo-0", Name: "Plan demo offload", Enabled: true, FailureMode: "fail-closed"},
	}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{RuleStore: store}

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPut, "/v1/rules/plan-demo-0", `{"name":"mutated"}`},
		{http.MethodDelete, "/v1/rules/plan-demo-0", ""},
		{http.MethodPost, "/v1/rules/plan-demo-0/toggle", `{"enabled":false}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			srv.handleRulesByID(w, req)
			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
			}
		})
	}
}
