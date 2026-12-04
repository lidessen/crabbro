package config

import (
	"github.com/lidessen/crabbro/internal/rule"
	"strings"
	"testing"
)

func TestBuildOffloadRules(t *testing.T) {
	p := &Plan{ID: "plan-id", Models: map[string]*ModelSpec{"my-model": {}}, Offload: []PlanOffloadSpec{{Protocol: "responses", Model: "my-model"}, {Protocol: "anthropic-messages", Model: "other/model"}, {Protocol: "anthropic-count-tokens", Model: "route", Match: &PlanOffloadMatch{PathPrefix: "/custom"}}}}
	rs, err := BuildOffloadRules(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 {
		t.Fatal(len(rs))
	}
	for i, want := range []struct{ host, path, prefix, model string }{{"api.openai.com", "/v1/responses", "", "plan-id/my-model"}, {"api.anthropic.com", "/v1/messages", "", "other/model"}, {"api.anthropic.com", "", "/custom", "route"}} {
		d, e := rule.ParseYAML(rs[i].Script)
		if e != nil {
			t.Fatal(e)
		}
		m := d.On.Request
		if m.Method != "POST" || m.Host != want.host || m.Path != want.path || m.PathPrefix != want.prefix || d.Request.Pipeline[0].With["model"] != want.model {
			t.Fatalf("entry %d: %+v", i, d)
		}
	}
	p.Offload = []PlanOffloadSpec{{Protocol: "responses", ModelOverrides: []PlanOffloadModelOverride{{Models: []string{"x"}, Target: "my-model"}}}}
	rs, err = BuildOffloadRules(p)
	if err != nil || !strings.Contains(rs[0].Script, "plan-id/my-model") {
		t.Fatalf("overrides: %v", err)
	}
	p.Offload = append(p.Offload, p.Offload[0])
	p.Offload[1].ID = "0"
	if _, err = BuildOffloadRules(p); err == nil {
		t.Fatal("duplicate ID accepted")
	}
	p.Offload = []PlanOffloadSpec{{Protocol: "responses"}}
	if _, err = BuildOffloadRules(p); err == nil {
		t.Fatal("missing model accepted")
	}
	disabled := false
	p.Enabled = &disabled
	if rs, err = BuildOffloadRules(p); err != nil || len(rs) != 0 {
		t.Fatal("disabled plan generated rules")
	}
}
func TestOffloadSchema(t *testing.T) {
	base := `version: 1
id: test
credential: test
endpoints:
  openai-responses:
    baseUrl: https://example.com/v1
models:
  model:
    endpoints: [openai-responses]
offload:
  - protocol: responses
    model: model
`
	if _, d := ValidatePlanBytes("test.yaml", "test", []byte(base)); len(d) > 0 {
		t.Fatalf("valid plan: %+v", d)
	}
	for _, change := range []string{strings.Replace(base, "protocol: responses", "protocol: invalid", 1), base + "    unexpected: true\n", strings.Replace(base, "model: model", "model: ''", 1), base + "  - id: '0'\n    protocol: responses\n    model: model\n"} {
		if _, d := ValidatePlanBytes("test.yaml", "test", []byte(change)); len(d) == 0 {
			t.Fatalf("invalid plan accepted: %s", change)
		}
	}
}
