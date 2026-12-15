package codec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

func TestGeminiDecisionsCodec(t *testing.T) {
	req := &ir.DecisionRequest{State: map[string]any{"item": "broken"}, Questions: map[string]ir.DecisionQuestion{
		"damaged":  {Type: "noul", Instructions: "Damaged?"},
		"queue":    {Type: "choice", Instructions: "Queue?", Criteria: map[string]string{"billing": "Payment", "replacements": "Damage"}},
		"severity": {Type: "score", Instructions: "Severity?", Criteria: map[string]string{"a": "None", "b": "Minor", "c": "Broken"}},
	}}
	b, err := EncodeGeminiDecisionRequest(req, "gemini-decision-1")
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Model     string `json:"model"`
		Input     string `json:"input"`
		Questions map[string]struct {
			Type     string `json:"type"`
			Criteria any    `json:"criteria"`
		} `json:"questions"`
	}
	if err = json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	if w.Model != "gemini-decision-1" || w.Input != `{"item":"broken"}` || w.Questions["damaged"].Type != "noul" || !reflect.DeepEqual(w.Questions["queue"].Criteria, map[string]any{"billing": "Payment", "replacements": "Damage"}) || !reflect.DeepEqual(w.Questions["severity"].Criteria, []any{"None", "Minor", "Broken"}) {
		t.Fatalf("request: %s", b)
	}
	response := `{"answers":{"damaged":{"type":"noul","noul":0.9,"confidence":0.8},"queue":{"type":"choice","choice":"replacements","confidence":0.9,"probabilities":{"billing":0.1,"replacements":0.9}},"severity":{"type":"score","score":1.9,"confidence":0.9,"probabilities":{"0":0.1,"1":0.2,"2":0.7},"legend":{"0":"None","1":"Minor","2":"Broken"}}},"usage":{"total_input_tokens":138,"total_output_tokens":0}}`
	got, err := DecodeGeminiDecisionResponse([]byte(response), req, "gemini-decision-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "native" || !got.Calibrated || got.Usage.InputTokens != 138 || got.Usage.OutputTokens != 0 || *got.Answers["damaged"].Noul != 0.9 || *got.Answers["damaged"].Confidence != 0.8 || got.Answers["queue"].Choice != "replacements" || got.Answers["queue"].Probabilities["billing"] != 0.1 || *got.Answers["severity"].Score != 1.9 || got.Answers["severity"].Probabilities["c"] != 0.7 {
		t.Fatalf("response: %#v", got)
	}
	for _, criteria := range []any{[]any{map[string]any{"label": "low", "description": "None"}, map[string]any{"label": "high", "description": "Broken"}}, []string{"None", "Broken"}, map[string]any{"a": map[string]any{"description": "None"}, "b": map[string]any{"description": "Broken"}}} {
		req.Questions["severity"] = ir.DecisionQuestion{Type: "score", Criteria: criteria}
		b, err = EncodeGeminiDecisionRequest(req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, &w); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(w.Questions["severity"].Criteria, []any{"None", "Broken"}) {
			t.Fatalf("criteria: %s", b)
		}
	}
	if _, err = DecodeGeminiDecisionResponse([]byte(`{"answers":{}}`), req, "m"); err == nil {
		t.Fatal("missing answer accepted")
	}
}

func TestGeminiDecisionIngressCodec(t *testing.T) {
	body := []byte(`{"model":"local","input":"state","questions":{"ok":{"type":"noul","instructions":"Ready?"},"queue":{"type":"choice","criteria":{"support":"Support"}},"severity":{"type":"score","criteria":["low","high"]}}}`)
	req, err := DecodeGeminiDecisionRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "local" || req.State != "state" || req.Questions["ok"].Instructions != "Ready?" ||
		!reflect.DeepEqual(req.Questions["queue"].Criteria, map[string]string{"support": "Support"}) ||
		!reflect.DeepEqual(req.Questions["severity"].Criteria, []string{"low", "high"}) {
		t.Fatalf("decoded request = %#v", req)
	}
	encoded, err := EncodeGeminiDecisionRequest(req, req.Model)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := DecodeGeminiDecisionRequest(encoded); err != nil || !reflect.DeepEqual(again, req) {
		t.Fatalf("request round-trip = %#v, %v", again, err)
	}

	response := []byte(`{"answers":{"ok":{"type":"noul","noul":0},"queue":{"type":"choice","choice":"support","confidence":0.8,"probabilities":{"support":0.8}},"severity":{"type":"score","score":0.9,"probabilities":{"1":0.9}}},"usage":{"total_input_tokens":12,"total_output_tokens":3}}`)
	resp, err := DecodeGeminiDecisionResponse(response, req, req.Model)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = EncodeGeminiDecisionResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := DecodeGeminiDecisionResponse(encoded, req, req.Model); err != nil || !reflect.DeepEqual(again, resp) {
		t.Fatalf("response round-trip = %#v, %v", again, err)
	}
}

func TestGeminiDecisionIngressRejectsUnsupportedRequests(t *testing.T) {
	for name, body := range map[string]string{
		"invalid JSON":     `{"input":`,
		"missing input":    `{"questions":{"ok":{"type":"noul"}}}`,
		"missing question": `{"input":"state","questions":{}}`,
		"wrong questions":  `{"input":"state","questions":[]}`,
		"unknown type":     `{"input":"state","questions":{"ok":{"type":"predicate"}}}`,
		"invalid choice":   `{"input":"state","questions":{"ok":{"type":"choice","criteria":[]}}}`,
		"unsupported MIME": `{"input":[{"type":"text","text":"test"},{"type":"image","mime_type":"image/jpeg","data":"AA=="}],"questions":{"ok":{"type":"noul"}}}`,
		"corrupt PNG":      `{"input":[{"type":"text","text":"test"},{"type":"image","mime_type":"image/png","data":"AA=="}],"questions":{"ok":{"type":"noul"}}}`,
		"streaming":        `{"input":"state","questions":{"ok":{"type":"noul"}},"stream":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeGeminiDecisionRequest([]byte(body)); err == nil {
				t.Fatal("unsupported request accepted")
			}
		})
	}
}

func TestGeminiDecisionIngressOperation(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/p/dev/v1beta/decisions", nil)
	info, err := ParseIngress(r, []byte(`{"model":"local"}`))
	if err != nil || info.Profile != "dev" || info.RequestedModel != "local" ||
		info.Family != protocol.FamilyDecision || info.Protocol != protocol.ProtocolGeminiDecisions ||
		info.Action == "decisions" || protocol.IngressProtocolForOperation(info.Action) != info.Protocol {
		t.Fatalf("unexpected Gemini decision ingress: %+v, %v", info, err)
	}
}

func TestGeminiDecisionInclusiveInput(t *testing.T) {
	resp := &ir.DecisionResponse{}
	resp.Usage.InputTokens = 30
	resp.Usage.CacheReadTokens = 60
	resp.Usage.CacheWriteTokens = 10
	resp.Usage.OutputTokens = 7
	body, err := EncodeGeminiDecisionResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	// Gemini Decisions only exposes aggregate input and output counts.
	got := ExtractUsageJSON(protocol.ProtocolGeminiDecisions, body)
	if got.InputTokens != 100 || got.OutputTokens != 7 || got.Total() != resp.Usage.Total() {
		t.Fatalf("unexpected Gemini Decisions usage %+v", got)
	}
}
