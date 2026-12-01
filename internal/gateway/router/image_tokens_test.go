package router

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestScreenshotInToolResultFitsDeepSeekContextWindow(t *testing.T) {
	router, snap, _, _ := setupRouterFixture(t)
	route := snap.Routes[0]
	route.Targets = []config.Target{{
		Plan: "glm-coding", Model: "deepseek.deepseek-v4.1-flash", EndpointProtocol: config.ProtocolOpenAIChat,
	}}
	snap.Plans["glm-coding"].Models[route.Targets[0].Model] = &config.ModelSpec{
		ContextWindow: 1_000_000, Capabilities: config.Capabilities{Tools: true, Vision: true},
	}

	data := testPNGBase64(t, 640, 480)
	prefix := `{"messages":[{"role":"user","content":"` + strings.Repeat("word ", 666_000) +
		`"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"test","content":[`
	suffix := `]}]}]}`
	imagePart := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}`
	body := []byte(prefix + imagePart + suffix)
	if int(float64(len(body))/3.5) <= 1_000_000 {
		t.Fatal("fixture must exceed the old byte-based limit")
	}

	signals := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", body)
	if signals.TurnPhase != PhaseToolLoop {
		t.Fatalf("turn phase = %q, want %q", signals.TurnPhase, PhaseToolLoop)
	}
	want := int(float64(len(body)-len(data))/3.5) + 206
	if got := signals.inputTokensForModel(route.Targets[0].Model); got != want {
		t.Fatalf("estimated %d input tokens, want %d", got, want)
	}
	selection, err := router.Select(context.Background(), snap, signals)
	if err != nil || len(selection.Candidates) != 1 {
		t.Fatalf("image request was not routed: %v", err)
	}

	textPart := `{"type":"text","text":"` + data + `"}`
	signals = ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", []byte(prefix+textPart+suffix))
	selection, err = router.Select(context.Background(), snap, signals)
	if err == nil || selection == nil || selection.Decision.Candidates[0].RejectReason != "exceeds model contextWindow" {
		t.Fatalf("oversized text request: selection=%+v, err=%v", selection, err)
	}
}

func TestExtractImageTokensByProtocol(t *testing.T) {
	data := testPNGBase64(t, 640, 480)
	url := "data:image/png;base64," + data
	for _, tc := range []struct {
		protocol, body, transport string
	}{
		{config.ProtocolOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`, url},
		{config.ProtocolOpenAIResponses, `{"input":[{"type":"function_call_output","output":[{"type":"input_image","image_url":"` + url + `"}]}]}`, url},
		{config.ProtocolGemini, `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + data + `"}}]}]}`, data},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			sig := ExtractSignals("", tc.protocol, config.FamilyGenerative, "", "", []byte(tc.body))
			want := int(float64(len(tc.body)-len(tc.transport))/3.5) + 206
			if got := sig.inputTokensForModel("deepseek-flash"); got != want {
				t.Fatalf("estimated %d input tokens, want %d", got, want)
			}
		})
	}
}

func TestDeepSeekVisionTokenGrid(t *testing.T) {
	for _, tc := range []struct {
		image requestImage
		want  int
	}{
		{requestImage{}, 1024},
		{requestImage{width: 100, height: 100}, 184},
		{requestImage{width: 640, height: 480}, 206},
		{requestImage{width: 800, height: 800}, 422},
		{requestImage{width: 1224, height: 1429}, 959},
		{requestImage{width: 9000, height: 1}, 1024},
		{requestImage{width: 1, height: 9000}, 1024},
	} {
		if got := deepSeekImageTokens(tc.image); got != tc.want {
			t.Errorf("%dx%d estimated %d visual tokens, want %d", tc.image.width, tc.image.height, got, tc.want)
		}
	}
}

func testPNGBase64(t *testing.T, width, height int) string {
	t.Helper()
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}
