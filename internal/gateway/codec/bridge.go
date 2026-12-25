package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
)

type protocolCodec interface {
	DecodeRequest(body []byte, ingress IngressInfo) (*ir.GenRequest, error)
	EncodeRequest(req *ir.GenRequest) ([]byte, error)
	DecodeResponse(body []byte) (*ir.GenResponse, error)
	EncodeResponse(resp *ir.GenResponse) ([]byte, error)
	NewStreamDecoder() streamDecoder
	NewStreamEncoder(requestedModel string, dst io.Writer) streamEncoder
}

type streamDecoder interface {
	Feed(event, data string) ([]ir.StreamEvent, bool, error)
	Flush() []ir.StreamEvent
}

type streamEncoder interface {
	Emit(ev ir.StreamEvent) error
	Close() error
}

// Bridge translates between wire protocols and DecisionIR <-> GenIR using canonical IRs.
// Target supplies only the information required to translate a request.
type Target interface {
	CodecTarget() (protocol, model string, extraBody map[string]any)
}

type Bridge struct{}

// NewBridge constructs a cross-protocol BridgeHandler.
func NewBridge() *Bridge { return &Bridge{} }

type bridgeState struct {
	origDecisionReq *ir.DecisionRequest
	ingressProto    string
	upstreamProto   string
	requestedModel  string
	targetModel     string
}

func codecFor(proto string) (protocolCodec, error) {
	switch proto {
	case protocol.ProtocolOpenAIChat:
		return oaChatCodec{}, nil
	case protocol.ProtocolOpenAIResponses:
		return oaResponsesCodec{}, nil
	case protocol.ProtocolAnthropic:
		return anthropicCodec{}, nil
	case protocol.ProtocolGemini:
		return geminiCodec{}, nil
	default:
		return nil, fmt.Errorf("no generative codec for protocol %q", proto)
	}
}

// HasGenerationOutput checks the canonical response content for visible text or a tool call.
func HasGenerationOutput(proto string, body []byte) (bool, error) {
	// The canonical Responses decoder only models text and function_call items.
	// Same-protocol validation must still recognize every other non-reasoning
	// output item (custom_tool_call, computer_call, web_search_call, ...),
	// otherwise valid tool/action responses are rejected as empty generations.
	if proto == protocol.ProtocolOpenAIResponses {
		return hasResponsesGenerationOutput(body)
	}
	c, err := codecFor(proto)
	if err != nil {
		return false, err
	}
	var resp *ir.GenResponse
	// Fast-path responses can contain multiple choices. The bridge encodes
	// only the first choice, while validation must consider every choice.
	switch c := c.(type) {
	case oaChatCodec:
		resp, err = c.decodeResponse(body, true)
	case geminiCodec:
		resp, err = c.decodeResponse(body, true)
	default:
		resp, err = c.DecodeResponse(body)
	}
	if err != nil {
		return false, err
	}
	for _, part := range resp.Content {
		if part.Kind == ir.PartToolUse || (part.Kind == ir.PartText && strings.TrimSpace(part.Text) != "") {
			return true, nil
		}
	}
	return false, nil
}

func hasResponsesGenerationOutput(body []byte) (bool, error) {
	var doc struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		} `json:"output"`
		OutputText string `json:"output_text"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return false, fmt.Errorf("decode openai-responses response: %w", err)
	}
	if strings.TrimSpace(doc.OutputText) != "" {
		return true, nil
	}
	for _, item := range doc.Output {
		switch item.Type {
		case "", "reasoning":
			continue
		case "message":
			for _, c := range item.Content {
				if strings.TrimSpace(c.Text) != "" || strings.TrimSpace(c.Refusal) != "" {
					return true, nil
				}
			}
		default:
			return true, nil
		}
	}
	return false, nil
}

// BuildUpstreamBody converts an incoming HTTP or Decision request into the upstream
// target's native protocol JSON payload, stripping cross-provider vendor signatures.
func (b *Bridge) BuildUpstreamBody(cand Target, ingress IngressInfo, rawBody []byte) ([]byte, any, error) {
	proto, model, extra := cand.CodecTarget()
	if ingress.Action == "count_tokens" && proto != protocol.ProtocolAnthropic {
		return nil, nil, fmt.Errorf("count_tokens is only supported by native anthropic targets")
	}
	st := &bridgeState{
		ingressProto:   ingress.Protocol,
		upstreamProto:  proto,
		requestedModel: ingress.RequestedModel,
		targetModel:    model,
	}

	var greq *ir.GenRequest
	var err error
	if ingress.Family == protocol.FamilyDecision {
		var dreq *ir.DecisionRequest
		var decErr error
		switch ingress.Protocol {
		case protocol.ProtocolOpenAIDecisions:
			dreq, decErr = DecodeOpenAIDecisionsRequest(rawBody)
		case protocol.ProtocolGeminiDecisions:
			dreq, decErr = DecodeGeminiDecisionRequest(rawBody)
		default:
			dreq, decErr = DecodeDecisionRequest(rawBody)
		}
		if decErr != nil {
			return nil, nil, decErr
		}
		if ingress.Protocol == protocol.ProtocolTypeSafeJev && proto != protocol.ProtocolOpenAIDecisions && proto != protocol.ProtocolGeminiDecisions {
			_, _, mimeType, imageErr := decisionImage(dreq)
			if imageErr != nil {
				return nil, nil, imageErr
			}
			if mimeType != "" && proto != protocol.ProtocolTypeSafeJev {
				return nil, nil, fmt.Errorf("image decision translation unsupported for %q", proto)
			}
		}
		st.origDecisionReq = dreq
		if protocol.ProtocolFamily(proto) == protocol.FamilyDecision {
			copyReq := *dreq
			copyReq.Model = model
			var body []byte
			switch proto {
			case protocol.ProtocolOpenAIDecisions:
				body, err = EncodeOpenAIDecisionsRequest(&copyReq)
			case protocol.ProtocolGeminiDecisions:
				body, err = EncodeGeminiDecisionRequest(&copyReq, model)
			default:
				body, err = EncodeDecisionRequest(&copyReq)
			}
			if err != nil {
				return nil, nil, err
			}
			if len(extra) > 0 {
				body, err = PatchModelAndExtraBody(body, proto, model, extra)
			}
			return body, st, err
		}
		if ingress.Protocol == protocol.ProtocolGeminiDecisions && len(dreq.Assets) > 0 {
			return nil, nil, fmt.Errorf("image decision translation unsupported for %q", proto)
		}
		greq, err = ir.DecisionToGenRequest(dreq, model)
		if err != nil {
			return nil, nil, err
		}
	} else {
		inCodec, inErr := codecFor(ingress.Protocol)
		if inErr != nil {
			return nil, nil, inErr
		}
		greq, err = inCodec.DecodeRequest(rawBody, ingress)
		if err != nil {
			return nil, nil, err
		}
		greq.Model = model
		greq.Stream = ingress.Stream
		if ingress.Protocol != proto {
			stripForeignThinkingSignatures(greq)
		}
	}

	if proto != protocol.ProtocolAnthropic {
		for _, t := range greq.Tools {
			if t.Type != "" && t.Type != "custom" {
				return nil, nil, fmt.Errorf("anthropic server tool %q (%s) is only supported by native anthropic targets", t.Type, t.Name)
			}
		}
	}
	if len(extra) > 0 {
		greq.ExtraBody = extra
	}
	upCodec, err := codecFor(proto)
	if err != nil {
		return nil, nil, err
	}
	upBody, err := upCodec.EncodeRequest(greq)
	if err != nil {
		return nil, nil, err
	}
	return upBody, st, nil
}

// TranslateResponse decodes the upstream response and re-encodes it into the ingress format.
func (b *Bridge) TranslateResponse(cand Target, ingress IngressInfo, state any, status int, hdr http.Header, body []byte) (int, http.Header, []byte, shared.TokenUsage, error) {
	proto, model, _ := cand.CodecTarget()
	if st, ok := state.(*bridgeState); ok && st.origDecisionReq != nil && protocol.ProtocolFamily(proto) == protocol.FamilyDecision {
		dresp, err := b.DecodeDecisionResponse(cand, state, body)
		if err != nil {
			return status, nil, nil, shared.TokenUsage{}, err
		}
		out, err := encodeIngressDecisionResponse(ingress.Protocol, dresp)
		h := make(http.Header)
		h.Set("Content-Type", "application/json")
		// This gateway-generated marker means the referenced image was validated and
		// encoded into a supported translated decision request; it does not attest
		// that the upstream model understood or used the image.
		if len(st.origDecisionReq.Assets) > 0 && st.ingressProto == protocol.ProtocolTypeSafeJev && (proto == protocol.ProtocolOpenAIDecisions || proto == protocol.ProtocolGeminiDecisions) {
			h.Set("X-Crabbro-Decision-Images", "preserved")
		}
		return status, h, out, dresp.Usage, err
	}
	upCodec, err := codecFor(proto)
	if err != nil {
		return status, nil, nil, shared.TokenUsage{}, err
	}
	gresp, err := upCodec.DecodeResponse(body)
	if err != nil {
		return status, nil, nil, shared.TokenUsage{}, err
	}
	if gresp.Model == "" {
		gresp.Model = firstNonEmpty(ingress.RequestedModel, model)
	}

	outHdr := make(http.Header)
	outHdr.Set("Content-Type", "application/json")

	if st, ok := state.(*bridgeState); ok && st.origDecisionReq != nil {
		dresp, dErr := ir.GenToDecisionResponse(st.origDecisionReq, gresp)
		if dErr != nil {
			return status, nil, nil, gresp.Usage, dErr
		}
		outBody, eErr := encodeIngressDecisionResponse(ingress.Protocol, dresp)
		if eErr != nil {
			return status, nil, nil, gresp.Usage, eErr
		}
		return http.StatusOK, outHdr, outBody, gresp.Usage, nil
	}

	inCodec, err := codecFor(ingress.Protocol)
	if err != nil {
		return status, nil, nil, gresp.Usage, err
	}
	outBody, err := inCodec.EncodeResponse(gresp)
	if err != nil {
		return status, nil, nil, gresp.Usage, err
	}
	return status, outHdr, outBody, gresp.Usage, nil
}

func encodeIngressDecisionResponse(proto string, resp *ir.DecisionResponse) ([]byte, error) {
	switch proto {
	case protocol.ProtocolOpenAIDecisions:
		return EncodeOpenAIDecisionsResponse(resp)
	case protocol.ProtocolGeminiDecisions:
		return EncodeGeminiDecisionResponse(resp)
	default:
		return EncodeDecisionResponse(resp)
	}
}

// StreamUpstreamError describes a protocol error event in the upstream stream.
// Its fields are upstream text, not safe diagnostics.
type StreamUpstreamError struct {
	Code, Message string
}

func (e *StreamUpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "upstream stream error"
}

// TranslateStream streams upstream SSE events through the upstream decoder -> GenIR -> ingress encoder.
func (b *Bridge) TranslateStream(cand Target, ingress IngressInfo, _ any, peeked []byte, src io.ReadCloser, dst io.Writer, flusher http.Flusher) (shared.TokenUsage, error) {
	proto, model, _ := cand.CodecTarget()
	upCodec, err := codecFor(proto)
	if err != nil {
		return shared.TokenUsage{}, err
	}
	inCodec, err := codecFor(ingress.Protocol)
	if err != nil {
		return shared.TokenUsage{}, err
	}
	dec := upCodec.NewStreamDecoder()
	enc := inCodec.NewStreamEncoder(firstNonEmpty(ingress.RequestedModel, model), dst)

	var totalUsage shared.TokenUsage
	emitAll := func(evs []ir.StreamEvent) error {
		for _, ev := range evs {
			if ev.Usage != nil {
				mergeMaxUsage(&totalUsage, *ev.Usage)
			}
			if err := enc.Emit(ev); err != nil {
				return err
			}
		}
		if flusher != nil && len(evs) > 0 {
			flusher.Flush()
		}
		return nil
	}

	reader := io.MultiReader(bytes.NewReader(peeked), src)
	if err := readSSEEvents(reader, func(event, data string) (bool, error) {
		if code, msg, isErr := DetectSSEError(proto, event, []byte(data)); isErr {
			tap := NewUsageTap(proto)
			_, _ = tap.processEvent(event, data)
			mergeMaxUsage(&totalUsage, tap.usage)
			return true, &StreamUpstreamError{Code: code, Message: msg}
		}
		evs, done, decErr := dec.Feed(event, data)
		if decErr != nil {
			return true, decErr
		}
		if err := emitAll(evs); err != nil {
			return true, err
		}
		return done, nil
	}); err != nil {
		return totalUsage, err
	}

	if err := emitAll(dec.Flush()); err != nil {
		return totalUsage, err
	}
	if err := enc.Close(); err != nil {
		return totalUsage, err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return totalUsage, nil
}

// EncodeDecision serializes a DecisionRequest for native TypeSafe Jev dispatch.
func (b *Bridge) EncodeDecision(dreq *ir.DecisionRequest) ([]byte, error) {
	return EncodeDecisionRequest(dreq)
}

// DecodeDecisionResponse converts an emulated generative response back into DecisionResponse.
func (b *Bridge) DecodeDecisionResponse(cand Target, state any, body []byte) (*ir.DecisionResponse, error) {
	proto, model, _ := cand.CodecTarget()
	st, ok := state.(*bridgeState)
	if !ok || st.origDecisionReq == nil {
		return nil, fmt.Errorf("missing original decision request state")
	}
	if proto == protocol.ProtocolGeminiDecisions {
		return DecodeGeminiDecisionResponse(body, st.origDecisionReq, model)
	}
	if proto == protocol.ProtocolOpenAIDecisions {
		return DecodeOpenAIDecisionsResponse(body, st.origDecisionReq)
	}
	if proto == protocol.ProtocolTypeSafeJev {
		var d ir.DecisionResponse
		if err := json.Unmarshal(body, &d); err != nil {
			return nil, err
		}
		for k := range st.origDecisionReq.Questions {
			if _, ok := d.Answers[k]; !ok {
				return nil, fmt.Errorf("missing decision answer %q", k)
			}
		}
		d.Mode = "native"
		d.Calibrated = true
		d.Usage = ExtractUsageJSON(proto, body)
		return &d, nil
	}
	upCodec, err := codecFor(proto)
	if err != nil {
		return nil, err
	}
	gresp, err := upCodec.DecodeResponse(body)
	if err != nil {
		return nil, err
	}
	dresp, err := ir.GenToDecisionResponse(st.origDecisionReq, gresp)
	if err != nil {
		return nil, err
	}
	dresp.Calibrated = false
	dresp.Mode = "emulated"
	dresp.Usage = gresp.Usage
	return dresp, nil
}

func stripForeignThinkingSignatures(req *ir.GenRequest) {
	if req == nil {
		return
	}
	for i := range req.System {
		req.System[i].Signature = ""
		req.System[i].RedactedData = ""
	}
	for mi := range req.Messages {
		parts := req.Messages[mi].Parts
		kept := parts[:0]
		for pi := range parts {
			switch parts[pi].Kind {
			case ir.PartThinking:
				// The target protocol/provider cannot prove the signature
				// origin, so encoders must see unsigned thinking (and drop it
				// when the target cannot consume unsigned reasoning).
				parts[pi].Signature = ""
			case ir.PartRedactedThinking:
				// Never carry an opaque encrypted blob across protocols.
				continue
			}
			kept = append(kept, parts[pi])
		}
		req.Messages[mi].Parts = kept
	}
}

// mergeExtraFields injects absent defaults from req.ExtraBody. When the
// request explicitly declared an empty tools list, skip tools and
// tool-selection defaults (tool_choice / toolConfig) so upstreams do not
// receive default tools or dangling tool-choice constraints.
func mergeExtraFields(payload map[string]any, req *ir.GenRequest) {
	if len(req.ExtraBody) == 0 {
		return
	}
	skipToolDefaults := req.ToolsSet && len(req.Tools) == 0
	for k, v := range req.ExtraBody {
		if skipToolDefaults && (k == "tools" || k == "tool_choice" || k == "toolConfig") {
			continue
		}
		if _, exists := payload[k]; !exists {
			payload[k] = v
		}
	}
}

func partsText(parts []ir.ContentPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Kind == ir.PartText && p.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func imagePartFromURL(u string) ir.ContentPart {
	if strings.HasPrefix(u, "data:") {
		rest := strings.TrimPrefix(u, "data:")
		if semi := strings.Index(rest, ";base64,"); semi > 0 {
			return ir.ContentPart{
				Kind:      ir.PartImage,
				MediaType: rest[:semi],
				Data:      rest[semi+len(";base64,"):],
			}
		}
	}
	return ir.ContentPart{Kind: ir.PartImage, URL: u}
}

func imagePartToDataURL(p ir.ContentPart) string {
	if p.URL != "" {
		return p.URL
	}
	return "data:" + firstNonEmpty(p.MediaType, "image/png") + ";base64," + p.Data
}

func parseStringOrSlice(v any) []string {
	switch s := v.(type) {
	case string:
		if s != "" {
			return []string{s}
		}
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok && str != "" {
				out = append(out, str)
			}
		}
		return out
	case []string:
		return s
	}
	return nil
}

func anyToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ReadSSEEvents dispatches complete events until the handler stops the stream.
func ReadSSEEvents(r io.Reader, handle func(event, data string) (bool, error)) error {
	return readSSEEvents(r, handle)
}

// WriteSSE writes a single JSON event.
func WriteSSE(w io.Writer, event string, payload any) error {
	return writeSSE(w, event, payload)
}
