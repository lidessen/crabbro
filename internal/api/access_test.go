package api

import (
	"testing"
	"time"
)

func TestLogAccess(t *testing.T) {
	for _, path := range []string{"/v1/status", "/v1/scope", "/v1/requests", "/v1/sessions/current", "/v1/rules", "/v1/mitm/status", "/v1/gateway/status", "/v1/gateway/plans", "/v1/gateway/routes", "/v1/gateway/usage", "/v1/gateway/policies/usage"} {
		if logAccess("GET", path, 200, 249*time.Millisecond) {
			t.Errorf("logged fast poll %s", path)
		}
		if !logAccess("GET", path, 200, 250*time.Millisecond) || !logAccess("GET", path, 400, 0) || !logAccess("POST", path, 200, 0) {
			t.Errorf("missing slow, failed or mutating request for %s", path)
		}
	}
	if !logAccess("GET", "/v1/requests/req_1", 200, 0) {
		t.Error("missing request detail")
	}
}
