package codec

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseIngressSessionHeaders(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/responses", nil)
	check := func(want string) {
		t.Helper()
		info, err := ParseIngress(req, []byte(`{"model":"m","prompt_cache_key":"body"}`))
		if err != nil || info.SessionHint != want {
			t.Fatalf("SessionHint = %q, err = %v, want %q", info.SessionHint, err, want)
		}
	}
	names := []string{"X-Crabbro-Session", "CommandCode-Session-Id", "X-Claude-Code-Session-Id", "session-id", "session_id", "x-session-affinity", "x-deepseek-harness-session-id", "agent-session-id", "x-session-id"}
	for _, name := range names {
		req.Header[strings.ToUpper(name)] = []string{" " + name + " "}
	}
	for _, name := range names {
		check(name)
		req.Header[strings.ToUpper(name)] = []string{"bad\x7f"}
	}
	check("body")
	req.Header.Set("session-id", "fallback")
	for _, invalid := range []string{"", "  ", "\tvalue", "a\nb", "a\x00b", "café", strings.Repeat("x", 257)} {
		req.Header.Set("CommandCode-Session-Id", invalid)
		check("fallback")
	}
	boundary := "a ~" + strings.Repeat("!", 253)
	req.Header.Add("CommandCode-Session-Id", boundary)
	check(boundary)
}
