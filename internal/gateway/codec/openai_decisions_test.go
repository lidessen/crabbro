package codec

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
)

func TestOpenAIDecisionsBridge(t *testing.T) {
	req := &ir.DecisionRequest{Model: "virtual", State: map[string]any{"a": 1}, Questions: map[string]ir.DecisionQuestion{"a": {Type: "noul", Instructions: "predicate"}, "b": {Type: "choice", Criteria: map[string]string{"z": "last", "a": "first"}}, "c": {Type: "score", Criteria: []string{"low", "high"}}}}
	b, err := EncodeOpenAIDecisionsRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var wire decisionWireRequest
	if err = json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Input != `{"a":1}` || wire.Questions[0].Type != "predicate" || wire.Questions[1].Choices[0].Value != "a" {
		t.Fatalf("request: %s", b)
	}
	back, err := DecodeOpenAIDecisionsRequest(b)
	if err != nil || back.Questions["a"].Type != "noul" {
		t.Fatalf("decode: %#v %v", back, err)
	}
	resp := []byte(`{"model":"gpt-6-luna","answers":[{"name":"a","type":"predicate","probability":0.9},{"name":"b","type":"choice","choice":"a","confidence":0.8,"probabilities":[{"value":"z","probability":0.2},{"value":"a","probability":0.8}]},{"name":"c","type":"score","score":0.0,"probabilities":[{"value":0,"label":"low","probability":1.0},{"value":1,"label":"high","probability":0.0}]}],"usage":{"input_tokens":54,"input_tokens_details":{"cached_tokens":3,"cache_write_tokens":2},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":1}}}`)
	result, err := DecodeOpenAIDecisionsResponse(resp, req)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Calibrated || *result.Answers["a"].Noul != 0.9 || result.Usage.InputTokens != 49 || result.Usage.CacheWriteTokens != 2 || result.Usage.CacheReadTokens != 3 || result.Usage.ReasoningTokens != 1 {
		t.Fatalf("response: %#v", result)
	}
	encoded, err := EncodeOpenAIDecisionsResponse(result)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Usage struct {
			Input int64 `json:"input_tokens"`
			Total int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatal(err)
	}
	if response.Usage.Input != 54 || response.Usage.Total != result.Usage.Total() {
		t.Fatalf("encoded usage: %+v", response.Usage)
	}
	roundTrip, err := DecodeOpenAIDecisionsResponse(encoded, req)
	if err != nil || roundTrip.Usage != result.Usage || !reflect.DeepEqual(result.Answers, roundTrip.Answers) {
		t.Fatalf("round trip: %#v %v", roundTrip, err)
	}
	for _, expected := range []string{`"probabilities":[{"value":"a","probability":0.8},{"value":"z","probability":0.2}]`, `"probabilities":[{"value":0,"label":"high","probability":0},{"value":1,"label":"low","probability":1}]`} {
		if !strings.Contains(string(encoded), expected) {
			t.Fatalf("missing %s in %s", expected, encoded)
		}
	}
	if _, err = DecodeOpenAIDecisionsResponse([]byte(`{"answers":[{"name":"a","type":"refusal"}]}`), req); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refusal: %v", err)
	}
	if _, err = DecodeOpenAIDecisionsResponse([]byte(`{"answers":[]}`), req); err == nil {
		t.Fatal("missing answer accepted")
	}
}
func TestOpenAIDecisionsProbabilityFormats(t *testing.T) {
	for _, tc := range []struct {
		name, probabilities string
		want                map[string]float64
	}{
		{"legacy object", `{"fast":0.24,"strong":0.76}`, map[string]float64{"fast": 0.24, "strong": 0.76}},
		{"numeric values and label", `[{"value":0,"probability":0.2},{"value":1.5,"probability":0.3},{"value":"x","label":"named","probability":0.5}]`, map[string]float64{"0": 0.2, "1.5": 0.3, "named": 0.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"answers":[{"name":"a","type":"choice","probabilities":` + tc.probabilities + `}]}`)
			result, err := DecodeOpenAIDecisionsResponse(body, nil)
			if err != nil || !reflect.DeepEqual(result.Answers["a"].Probabilities, tc.want) {
				t.Fatalf("result: %#v, error: %v", result, err)
			}
		})
	}
}

func TestOpenAIDecisionsIngressURL(t *testing.T) {
	r := httptest.NewRequest("POST", "/p/dev/v1/decisions", nil)
	info, err := ParseIngress(r, []byte(`{"model":"gpt-6-luna","prompt_cache_key":"session"}`))
	if err != nil || info.Protocol != config.ProtocolOpenAIDecisions || info.SessionHint != "session" || info.Profile != "dev" {
		t.Fatalf("ingress %#v: %v", info, err)
	}
	for _, base := range []string{"https://api.openai.com", "https://api.openai.com/v1"} {
		u, err := BuildUpstreamURL(base, config.ProtocolOpenAIDecisions, "decisions", "m", "", false)
		if err != nil || u != "https://api.openai.com/v1/decisions" {
			t.Fatalf("url %q: %v", u, err)
		}
	}
}

func TestOpenAIDecisionsRefusalClassification(t *testing.T) {
	req := &ir.DecisionRequest{
		Model: "gpt-6-luna",
		State: "hello",
		Questions: map[string]ir.DecisionQuestion{
			"a": {Type: ir.DecisionKindNoul, Instructions: "a?"},
			"x": {Type: ir.DecisionKindNoul, Instructions: "x?"},
		},
	}

	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{
			name: "single refusal",
			body: `{"model":"gpt-6-luna","answers":[{"name":"x","type":"refusal"}]}`,
			want: []string{"x"},
		},
		{
			name: "mixed answered and refused",
			body: `{"model":"gpt-6-luna","answers":[{"name":"a","type":"predicate","probability":0.8},{"name":"x","type":"refusal","reason":"policy"}]}`,
			want: []string{"x"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeOpenAIDecisionsResponse([]byte(tc.body), req)
			var refusalErr *ir.DecisionRefusalError
			if !errors.As(err, &refusalErr) {
				t.Fatalf("got err %v, want *ir.DecisionRefusalError", err)
			}
			if !reflect.DeepEqual(refusalErr.Questions, tc.want) {
				t.Fatalf("refused questions = %v, want %v", refusalErr.Questions, tc.want)
			}
			if err.Error() != `decision question "x" refused` {
				t.Fatalf("err.Error() = %q", err.Error())
			}
		})
	}

	for _, bad := range []string{
		`{"answers":[{"name":"a","type":"predicate","probability":0.8}]}`,
		`{"answers":[{"name":"a","type":"bogus"},{"name":"x","type":"refusal"}]}`,
		`{"answers":[{"name":"a","type":"choice","choice":"yes"},{"name":"x","type":"refusal"}]}`,
		`{not json`,
	} {
		_, err := DecodeOpenAIDecisionsResponse([]byte(bad), req)
		if err == nil {
			t.Fatalf("expected error for %s", bad)
		}
		var refusalErr *ir.DecisionRefusalError
		if errors.As(err, &refusalErr) {
			t.Fatalf("malformed response %s misclassified as DecisionRefusalError: %v", bad, err)
		}
	}
}
