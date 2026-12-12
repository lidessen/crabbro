package config

import (
	"bytes"
	"fmt"
	"testing"
)

func TestPlanRequiresOneLogin(t *testing.T) {
	base := "version: 1\nid: test\nprovider: openai\n%s\nendpoints:\n  openai-responses:\n    baseUrl: https://api.openai.com/v1\nmodels:\n  model: {}\n"
	const oauth = "siwc: {sessionRef: session, hostIdRef: host}"
	for _, tc := range []struct{ name, input, ref string }{
		{"api key", "credential: key", "key"},
		{"oauth", oauth, "session"},
		{"missing", "", ""},
		{"both", "credential: key\n" + oauth, ""},
		{"credential list", "credential: [key, other]", ""},
		{"removed credentials", "credentials: {refs: [key, other]}", ""},
		{"removed auth pool", "auth: {kind: key-pool, refs: [key, other]}", ""},
		{"removed auth key", "auth: {kind: api-key, ref: key}", ""},
		{"removed auth oauth", "auth: {kind: oauth-siwc, sessionRef: session, hostIdRef: host}", ""},
		{"same session and host ref", "siwc: {sessionRef: session, hostIdRef: session}", ""},
		{"oauth proxy", oauth + "\nproxyUrl: https://example.com", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, diags := ValidatePlanBytes("test.yaml", "test", []byte(fmt.Sprintf(base, tc.input)))
			if (len(diags) == 0) != (tc.ref != "") || plan.CredentialRef() != tc.ref {
				t.Fatalf("plan = %+v, diagnostics = %+v", plan, diags)
			}
		})
	}
	untrusted := bytes.ReplaceAll([]byte(fmt.Sprintf(base, oauth)), []byte("https://api.openai.com/v1"), []byte("https://example.com/v1"))
	if _, diags := ValidatePlanBytes("test.yaml", "test", untrusted); len(diags) == 0 {
		t.Fatal("unpinned OAuth endpoint accepted")
	}
}
