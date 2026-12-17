package codec

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

func TestDecisionImageTranslation(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	raw, _ := json.Marshal(map[string]any{"model": "decision", "state": map[string]any{"text": "hello", "image": "window"}, "assets": map[string]any{"window": map[string]any{"type": "image", "format": "png", "data_base64": data}}, "questions": map[string]any{"ok": map[string]any{"type": "noul", "instructions": "ok?"}}})
	ingress := IngressInfo{Family: config.FamilyDecision, Protocol: config.ProtocolTypeSafeJev, Action: "systemone"}
	for _, tc := range []struct{ proto, expected string }{{config.ProtocolOpenAIDecisions, "data:image/png;base64," + data}, {config.ProtocolGeminiDecisions, data}} {
		t.Run(tc.proto, func(t *testing.T) {
			b, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: tc.proto}, ingress, raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tc.expected) || !strings.Contains(string(b), "hello") || !strings.Contains(string(b), "ok?") {
				t.Fatalf("lost content: %s", b)
			}
		})
	}
	for _, bad := range [][]byte{bytes.Replace(raw, []byte(`"window"`), []byte(`"missing"`), 1), bytes.Replace(raw, []byte(data), []byte("bad"), 1)} {
		if _, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: config.ProtocolOpenAIDecisions}, ingress, bad); err == nil {
			t.Fatal("invalid image accepted")
		}
	}
	if _, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: config.ProtocolAnthropic}, ingress, raw); err == nil {
		t.Fatal("unsupported image route accepted")
	}
}

func TestGeminiDecisionImageIngress(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	raw := []byte(`{"input":[{"type":"text","text":"hello"},{"type":"image","mime_type":"image/png","data":"` + data + `"}],"questions":{"ok":{"type":"noul"}}}`)
	ingress := IngressInfo{Family: config.FamilyDecision, Protocol: config.ProtocolGeminiDecisions}
	for _, tc := range []struct{ proto, expected string }{
		{config.ProtocolTypeSafeJev, `"data_base64":"` + data + `"`},
		{config.ProtocolOpenAIDecisions, "data:image/png;base64," + data},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			body, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: tc.proto}, ingress, raw)
			if err != nil || !strings.Contains(string(body), tc.expected) || !strings.Contains(string(body), "hello") {
				t.Fatalf("image translation = %s, %v", body, err)
			}
		})
	}
	if _, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: config.ProtocolOpenAIChat}, ingress, raw); err == nil {
		t.Fatal("image emulation accepted")
	}
}

func TestDecisionJPEGTranslation(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	ingress := IngressInfo{Family: config.FamilyDecision, Protocol: config.ProtocolTypeSafeJev, Action: "systemone"}
	build := func(format, payload, proto string) ([]byte, error) {
		raw := []byte(`{"state":{"text":"hello","image":"window"},"assets":{"window":{"type":"image","format":"` + format + `","data_base64":"` + payload + `"}},"questions":{"ok":{"type":"noul","instructions":"ok?"}}}`)
		body, _, err := NewBridge().BuildUpstreamBody(router.Candidate{EndpointProto: proto}, ingress, raw)
		return body, err
	}
	for _, format := range []string{"jpeg", "jpg"} {
		t.Run(format, func(t *testing.T) {
			body, err := build(format, data, config.ProtocolOpenAIDecisions)
			if err != nil || !bytes.Contains(body, []byte("data:image/jpeg;base64,"+data)) {
				t.Fatalf("OpenAI JPEG translation failed: %v", err)
			}
			body, err = build(format, data, config.ProtocolGeminiDecisions)
			if err != nil || !bytes.Contains(body, []byte(`"mime_type":"image/jpeg"`)) {
				t.Fatalf("Gemini JPEG translation failed: %v", err)
			}
			req, err := DecodeGeminiDecisionRequest(body)
			if err != nil {
				t.Fatal(err)
			}
			if asset := req.Assets["input"]; asset.Format != "jpeg" || asset.DataBase64 != data {
				t.Fatal("Gemini round trip lost JPEG format or data")
			}
			body, err = build(format, data, config.ProtocolTypeSafeJev)
			if err != nil || !bytes.Contains(body, []byte(data)) {
				t.Fatalf("native JPEG forwarding failed: %v", err)
			}
		})
	}
	if _, err := build("png", data, config.ProtocolGeminiDecisions); err == nil {
		t.Fatal("accepted JPEG labeled as PNG")
	}
	truncated := base64.StdEncoding.EncodeToString(buf.Bytes()[:buf.Len()-4])
	if _, err := build("jpeg", truncated, config.ProtocolOpenAIDecisions); err == nil {
		t.Fatal("accepted truncated JPEG")
	}
}

func TestGeminiDecisionWebP(t *testing.T) {
	// One transparent pixel encoded as lossless WebP.
	const data = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="
	body := []byte(`{"input":[{"type":"text","text":"hello"},{"type":"image","mime_type":"image/webp","data":"` + data + `"}],"questions":{"ok":{"type":"noul"}}}`)
	req, err := DecodeGeminiDecisionRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := EncodeOpenAIDecisionsRequest(req)
	if err != nil || !bytes.Contains(out, []byte("data:image/webp;base64,"+data)) {
		t.Fatalf("WebP translation failed: %v", err)
	}
}
