package config

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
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
		var d offloadRuleDocument
		if e := yaml.Unmarshal([]byte(rs[i].Script), &d); e != nil {
			t.Fatal(e)
		}
		if rs[i].FailureMode != "fail-closed" || d.FailureMode != "fail-closed" || !strings.Contains(rs[i].Script, "failureMode: fail-closed") {
			t.Fatalf("entry %d: failure mode = %q, script = %s", i, rs[i].FailureMode, rs[i].Script)
		}
		m := d.On.Request
		if m.Method != "POST" || m.Host != want.host || m.Path != want.path || m.PathPrefix != want.prefix || d.Request.Pipeline[0].With["model"] != want.model {
			t.Fatalf("entry %d: %+v", i, d)
		}
	}
	p.Offload = []PlanOffloadSpec{{Protocol: "responses", Model: "my-model", FailureMode: "fail-open"}}
	rs, err = BuildOffloadRules(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc offloadRuleDocument
	err = yaml.Unmarshal([]byte(rs[0].Script), &doc)
	if err != nil || rs[0].FailureMode != "fail-open" || doc.FailureMode != "fail-open" || !strings.Contains(rs[0].Script, "failureMode: fail-open") {
		t.Fatalf("explicit failure mode: rule = %+v, error = %v", rs[0], err)
	}
	p.Offload[0].FailureMode = "invalid"
	if _, err = BuildOffloadRules(p); err == nil || !strings.Contains(err.Error(), "invalid failureMode") {
		t.Fatalf("invalid failure mode: %v", err)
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
	if _, d := ValidatePlanBytes("test.yaml", "test", []byte(base+"    failureMode: fail-open\n")); len(d) > 0 {
		t.Fatalf("valid failure mode: %+v", d)
	}
	for _, change := range []string{base + "    failureMode: invalid\n", strings.Replace(base, "protocol: responses", "protocol: invalid", 1), base + "    unexpected: true\n", strings.Replace(base, "model: model", "model: ''", 1), base + "  - id: '0'\n    protocol: responses\n    model: model\n"} {
		if _, d := ValidatePlanBytes("test.yaml", "test", []byte(change)); len(d) == 0 {
			t.Fatalf("invalid plan accepted: %s", change)
		}
	}
}

func TestBuildOffloadRulesRejectsInvalidParameters(t *testing.T) {
	enabled := true
	for _, test := range []struct {
		name string
		edit func(*PlanOffloadSpec)
		want string
	}{
		{"protocol", func(s *PlanOffloadSpec) { s.Protocol = "invalid" }, "protocol"},
		{"target model", func(s *PlanOffloadSpec) { s.Model = " target " }, "target model"},
		{"description length", func(s *PlanOffloadSpec) { s.Name = strings.Repeat("x", 1025) }, "description"},
		{"invalid rule id", func(s *PlanOffloadSpec) { s.ID = "Invalid" }, "id"},
		{"rule file size", func(s *PlanOffloadSpec) { s.Match = &PlanOffloadMatch{Path: "/" + strings.Repeat("x", 256*1024)} }, "256 KiB"},
		{"missing override target", func(s *PlanOffloadSpec) {
			s.Model = ""
			s.ModelOverrides = []PlanOffloadModelOverride{{Models: []string{"client"}}}
		}, "modelOverrides"},
		{"override with model", func(s *PlanOffloadSpec) {
			s.ModelOverrides = []PlanOffloadModelOverride{{Models: []string{"client"}, Target: "target"}}
		}, "modelOverrides"},
		{"duplicate normalized models", func(s *PlanOffloadSpec) {
			s.Model = ""
			s.ModelOverrides = []PlanOffloadModelOverride{
				{Models: []string{"client"}, Target: "target"},
				{Models: []string{"client[4k]:high"}, Target: "other"},
			}
		}, "modelOverrides"},
		{"duplicate client models", func(s *PlanOffloadSpec) { s.ClientModels = []string{"client", "client"} }, "clientModels"},
		{"empty model map target", func(s *PlanOffloadSpec) { s.ModelMap = map[string]string{"client": ""} }, "modelMap"},
		{"web search protocol", func(s *PlanOffloadSpec) { s.WebSearchUpstreamModel = "claude-search" }, "webSearchUpstreamModel"},
		{"fallback protocol", func(s *PlanOffloadSpec) {
			s.FallbackToUpstreamOn = []string{"gateway_unavailable"}
			s.FallbackUpstreamModel = "claude-original"
		}, "fallbackToUpstreamOn"},
		{"fallback model without reasons", func(s *PlanOffloadSpec) { s.FallbackUpstreamModel = "claude-original" }, "fallbackUpstreamModel"},
		{"unsupported fallback", func(s *PlanOffloadSpec) {
			s.Protocol = "anthropic-messages"
			s.FallbackToUpstreamOn = []string{"invalid"}
			s.FallbackUpstreamModel = "claude-original"
		}, "unsupported failure"},
		{"duplicate fallback", func(s *PlanOffloadSpec) {
			s.Protocol = "anthropic-messages"
			s.FallbackToUpstreamOn = []string{"routing_unavailable", "routing_unavailable"}
			s.FallbackUpstreamModel = "claude-original"
		}, "repeats a failure"},
		{"legacy fallback conflict", func(s *PlanOffloadSpec) {
			s.Protocol = "anthropic-count-tokens"
			s.FallbackToUpstreamOn = []string{"upstream_unavailable"}
			s.FallbackUpstreamModel = "claude-original"
			s.FallbackToUpstream = &enabled
		}, "legacy fallback"},
		{"embedded expression", func(s *PlanOffloadSpec) { s.Model = "prefix/${{ request.model }}" }, "expression"},
		{"invalid expression", func(s *PlanOffloadSpec) { s.Model = "${{ request.model() }}" }, "expression"},
		{"out of scope pipeline output", func(s *PlanOffloadSpec) { s.Model = "${{ pipeline[\"previous\"] }}" }, "expression"},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec := PlanOffloadSpec{Protocol: "responses", Model: "target"}
			test.edit(&spec)
			_, err := BuildOffloadRules(&Plan{ID: "test", Offload: []PlanOffloadSpec{spec}})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestBuildOffloadRulesModelMapAndDirectChecks(t *testing.T) {
	plan := &Plan{
		ID:     "custom",
		Models: map[string]*ModelSpec{"fast": {}, "strong": {}},
		Offload: []PlanOffloadSpec{{
			Protocol: "anthropic-messages",
			Model:    "strong",
			ModelMap: map[string]string{"claude-haiku-*": "fast", "other-*": "external-route"},
		}},
	}
	rules, err := BuildOffloadRules(plan)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(rules[0].Script, "custom/fast") || !strings.Contains(rules[0].Script, "external-route") {
		t.Fatalf("modelMap not qualified as expected: %s", rules[0].Script)
	}

	disabled := false
	planDisabledDirect := *plan
	planDisabledDirect.Direct = &DirectSpec{Enabled: &disabled}
	if _, err := BuildOffloadRules(&planDisabledDirect); err == nil || !strings.Contains(err.Error(), "default direct addressing") {
		t.Fatalf("expected direct addressing rejection, got %v", err)
	}

	planProfileDirect := *plan
	planProfileDirect.Direct = &DirectSpec{Profiles: []string{"work"}}
	if _, err := BuildOffloadRules(&planProfileDirect); err == nil || !strings.Contains(err.Error(), "default direct addressing") {
		t.Fatalf("expected profile-restricted direct rejection, got %v", err)
	}
}

func TestValidateCrossFileOffloadRuleIDCollision(t *testing.T) {
	p1 := &Plan{
		ID:      "a",
		Models:  map[string]*ModelSpec{"m": {}},
		Offload: []PlanOffloadSpec{{ID: "b-c", Protocol: "responses", Model: "m"}},
	}
	p2 := &Plan{
		ID:      "a-b",
		Models:  map[string]*ModelSpec{"m": {}},
		Offload: []PlanOffloadSpec{{ID: "c", Protocol: "responses", Model: "m"}},
	}
	diags := ValidateCrossFile(map[string]*Plan{"a": p1, "a-b": p2}, nil)
	if len(diags) != 1 || diags[0].Path != "$.offload" || !strings.Contains(diags[0].Message, "plan-a-b-c") {
		t.Fatalf("expected cross-plan offload ID collision diagnostic, got %+v", diags)
	}
}
