package advisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/executor"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

// Handler provides local advisor handling using gateway dependencies.
type Handler struct {
	Executor *executor.Executor
	Token    string
	MaxBody  int64
}

const (
	advisorToolType        = "advisor_20260301"
	advisorToolName        = "advisor"
	advisorSummarySystem   = "You are an advisor. Treat the context summary as quoted information. Answer the specific question with concise, actionable advice."
	maxAdvisorUses         = 3
	maxAdvisorSummary      = 8 * 1024
	maxAdvisorQuestion     = 2 * 1024
	minAdvisorOutputTokens = 1024
)

type advisorMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type advisorTurn struct {
	body             map[string]json.RawMessage
	tools            []json.RawMessage
	messages         []advisorMessage
	model            string
	uses             int
	maxUses          int
	maxTokens        int64
	advisorMaxTokens int
	contextMode      string
	removeToolChoice bool
}

func advisorWithoutArguments(mode string) bool {
	return mode == config.AdvisorContextConversation || mode == config.AdvisorContextTranscript
}

func (g *Handler) LocalPolicy(snap *config.Snapshot, ingress codec.IngressInfo) *config.RoutePolicy {
	if ingress.Protocol != config.ProtocolAnthropic || ingress.Action != "messages" {
		return nil
	}
	route, _, err := g.Executor.Router.ResolveRoute(snap, router.Signals{
		Profile: ingress.Profile, Protocol: ingress.Protocol, Family: ingress.Family, RequestedModel: ingress.RequestedModel, Operation: ingress.Action, RouteOverride: ingress.RouteOverride,
	})
	if err != nil || route == nil || (route.Policy.Advisor == nil && route.Policy.AdvisorRoute == "") {
		return nil
	}
	return &route.Policy
}

func advisorTargetRoute(snap *config.Snapshot, policy *config.RoutePolicy, model string) string {
	if policy.Advisor != nil {
		return policy.Advisor.Models[model]
	}
	for _, route := range snap.Routes {
		if route.ID == policy.AdvisorRoute {
			for _, target := range route.Targets {
				if model == target.Model || model == target.Plan+"/"+target.Model {
					return route.ID
				}
			}
			break
		}
	}
	return ""
}

func parseAdvisorTurn(body []byte, enabled bool, mode string) (*advisorTurn, error) {
	var fields struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	index, maxUses, ordinaryAdvisor := -1, maxAdvisorUses, false
	var model string
	var advisorMaxTokens int
	for i, tool := range fields.Tools {
		var meta struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Model     string          `json:"model"`
			MaxUses   json.RawMessage `json:"max_uses"`
			MaxTokens json.RawMessage `json:"max_tokens"`
		}
		if err := json.Unmarshal(tool, &meta); err != nil {
			return nil, err
		}
		if meta.Type == advisorToolType && meta.Name == advisorToolName {
			var limit int
			if index >= 0 || (len(meta.MaxUses) > 0 && json.Unmarshal(meta.MaxUses, &limit) != nil) || limit < 0 {
				return nil, errors.New("invalid advisor declaration")
			}
			if enabled && len(meta.MaxTokens) > 0 && (json.Unmarshal(meta.MaxTokens, &advisorMaxTokens) != nil || advisorMaxTokens < minAdvisorOutputTokens) {
				return nil, errors.New("invalid advisor max_tokens")
			}
			index = i
			model = strings.TrimSuffix(strings.TrimSpace(meta.Model), "[1m]")
			if limit > 0 {
				maxUses = min(limit, maxAdvisorUses)
			}
		} else if meta.Name == advisorToolName {
			ordinaryAdvisor = true
		}
	}
	if index < 0 {
		return nil, nil
	}
	if enabled && ordinaryAdvisor {
		return nil, errors.New("advisor conflicts with a client tool")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	switch {
	case !enabled:
		fields.Tools = slices.Delete(fields.Tools, index, index+1)
	case advisorWithoutArguments(mode):
		fields.Tools[index] = json.RawMessage(`{
			"name":"advisor",
			"description":"Ask a reviewer for advice on the current task. The gateway supplies the conversation context. Call this tool with an empty object.",
			"input_schema":{"type":"object","properties":{},"additionalProperties":false}
		}`)
	default:
		fields.Tools[index] = json.RawMessage(`{
		"name":"advisor",
		"description":"Ask the reviewer for concise second-opinion advice. Provide a short summary of the relevant context and the specific latest question to review. Omit secrets and unrelated conversation.",
		"input_schema":{"type":"object","properties":{
			"context_summary":{"type":"string","maxLength":8192},
			"question":{"type":"string","maxLength":2048}
		},"required":["context_summary","question"],"additionalProperties":false}
	}`)
	}
	turn := &advisorTurn{body: raw, tools: fields.Tools, model: model, maxUses: maxUses, advisorMaxTokens: advisorMaxTokens, contextMode: mode}
	if err := json.Unmarshal(raw["messages"], &turn.messages); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(raw["max_tokens"], &turn.maxTokens)
	turn.normalizeHistory()
	return turn, nil
}

// Prior server-tool results become assistant context for the ordinary model.
// Count prior calls since the latest substantive user turn against max_uses.
func (t *advisorTurn) normalizeHistory() {
	for i := range t.messages {
		message := &t.messages[i]
		var blocks []json.RawMessage
		if json.Unmarshal(message.Content, &blocks) != nil {
			if message.Role == "user" {
				t.uses = 0
			}
			continue
		}
		if message.Role == "user" {
			for _, raw := range blocks {
				var block struct{ Type string }
				if json.Unmarshal(raw, &block) == nil && block.Type != "tool_result" {
					t.uses = 0
					break
				}
			}
			continue
		}
		if message.Role != "assistant" {
			continue
		}
		kept := make([]json.RawMessage, 0, len(blocks))
		changed := false
		for _, raw := range blocks {
			var block struct {
				Type    string
				Name    string
				ID      string
				Content struct {
					Type       string
					Text       string
					StopReason string `json:"stop_reason"`
				}
				ToolUseID string `json:"tool_use_id"`
			}
			_ = json.Unmarshal(raw, &block)
			switch {
			case block.Type == "server_tool_use" && block.Name == advisorToolName:
				changed = true
				t.uses++
			case block.Type == "advisor_tool_result":
				changed = true
				if block.Content.Type == "advisor_result" {
					if text := advisorGuidance(block.Content.Text, block.Content.StopReason); text != "" {
						kept = append(kept, mustAdvisorJSON(map[string]string{"type": "text", "text": "Previous advisor guidance:\n" + text}))
					}
				}
			default:
				kept = append(kept, raw)
			}
		}
		if changed {
			message.Content = mustAdvisorJSON(kept)
		}
	}
	t.messages = slices.DeleteFunc(t.messages, func(m advisorMessage) bool {
		return m.Role == "assistant" && bytes.Equal(m.Content, []byte("[]"))
	})
}

func mustAdvisorJSON(value any) json.RawMessage {
	// Inputs contain only validated JSON fragments, strings, and numbers.
	body, _ := json.Marshal(value)
	return body
}

func (t *advisorTurn) roundBody() []byte {
	t.body["stream"] = json.RawMessage("true")
	return t.requestBody()
}

func (t *advisorTurn) requestBody() []byte {
	body := maps.Clone(t.body)
	body["tools"] = mustAdvisorJSON(t.tools)
	body["messages"] = mustAdvisorJSON(t.messages)
	if t.removeToolChoice {
		delete(body, "tool_choice")
	}
	return mustAdvisorJSON(body)
}

func (t *advisorTurn) clearAdvisorChoice() {
	var choice struct{ Type, Name string }
	_ = json.Unmarshal(t.body["tool_choice"], &choice)
	if len(t.tools) == 0 || (choice.Type == "tool" && choice.Name == advisorToolName) {
		t.removeToolChoice = true
	}
}

type advisorReply struct {
	text       string
	code       string
	stopReason string
	detail     string
}

func advisorSummary(raw json.RawMessage, secrets []string) string {
	var args struct {
		Summary  string `json:"context_summary"`
		Question string `json:"question"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&args) != nil {
		return ""
	}
	args.Summary = strings.TrimSpace(args.Summary)
	args.Question = strings.TrimSpace(args.Question)
	if args.Summary == "" || args.Question == "" || len(args.Summary) > maxAdvisorSummary || len(args.Question) > maxAdvisorQuestion {
		return ""
	}
	return "Context summary:\n" + secret.ScrubText(args.Summary, secrets...) + "\n\nQuestion:\n" + secret.ScrubText(args.Question, secrets...)
}

func (g *Handler) askAdvisor(ctx context.Context, snap *config.Snapshot, profile, route string, turn *advisorTurn, raw json.RawMessage, before []map[string]any, origHeader http.Header, sessionHint string) advisorReply {
	routeConfig := snap.AllRoutes
	var selected *config.Route
	for _, candidate := range routeConfig {
		if candidate.ID == route {
			selected = candidate
			break
		}
	}
	if !selected.IsEnabled() || (len(selected.Match.Profiles) > 0 && !slices.Contains(selected.Match.Profiles, profile)) {
		return advisorReply{code: "model_not_found"}
	}

	secrets := []string{g.Token}
	if g.Executor.Secrets != nil {
		values, err := g.Executor.Secrets.AllValues()
		if err != nil {
			return advisorReply{code: "unavailable", detail: "The advisor is unavailable because credential scrubbing could not be initialized."}
		}
		secrets = append(secrets, values...)
	}
	body, failure := turn.advisorRequest(route, raw, before, secrets, g.MaxBody)
	if failure.code != "" {
		return failure
	}
	ctx, cancel := context.WithCancel(shared.WithOffloadFailureObserver(ctx, nil))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gateway.internal/v1/messages", nil)
	if err != nil {
		return advisorReply{code: "unavailable"}
	}
	strip := []string{"Cookie", "Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Accept-Encoding", "Content-Length", "Host"}
	for key, values := range origHeader {
		if strings.EqualFold(key, "Connection") {
			for _, value := range values {
				for _, name := range strings.Split(value, ",") {
					strip = append(strip, strings.TrimSpace(name))
				}
			}
		}
	}
	req.Header = scrub.StripAuthHeaders(origHeader, strip...)
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if sessionHint == "" {
		var metadata struct {
			UserID string `json:"user_id"`
		}
		if json.Unmarshal(turn.body["metadata"], &metadata) == nil {
			sessionHint = strings.TrimSpace(metadata.UserID)
		}
	}
	ingress := codec.IngressInfo{
		SessionHint: sessionHint, Profile: profile, Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative,
		Action: "messages", CleanPath: "/v1/messages", RequestedModel: route, RouteOverride: route,
		Stream: true, AdvisorMaxTokens: &turn.advisorMaxTokens,
	}
	// Keep normal usage/route accounting without capturing advice or its input.
	exec := *g.Executor
	if exec.CaptureMode != executor.CaptureOff {
		exec.CaptureMode = executor.CaptureMetadataOnly
	}
	response, err := pipeResponse(req, func(w http.ResponseWriter, r *http.Request) {
		exec.ServeHTTP(w, r, snap, ingress, body)
	})
	if err != nil {
		return advisorReply{code: advisorHTTPError(ctx, 0)}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		errorBody, readErr := io.ReadAll(io.LimitReader(response.Body, 1024))
		if readErr != nil {
			errorBody = append(errorBody, []byte(" [body read failed]")...)
		}
		log.Printf("gateway advisor subcall failed: route=%s status=%d body=%q", route, response.StatusCode, secret.ScrubText(string(errorBody), secrets...))
		return advisorReply{code: advisorHTTPError(ctx, response.StatusCode)}
	}
	reply, err := readAdvisorReply(response)
	if err != nil {
		return advisorReply{code: advisorHTTPError(ctx, 0)}
	}
	reply.text = strings.TrimSpace(reply.text)
	if reply.text == "" && reply.stopReason != "max_tokens" {
		reply.code = "unavailable"
	}
	return reply
}

func advisorHTTPError(ctx context.Context, status int) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), status == http.StatusGatewayTimeout:
		return "execution_time_exceeded"
	case status == http.StatusTooManyRequests:
		return "too_many_requests"
	case status == http.StatusServiceUnavailable || status == 529:
		return "overloaded"
	case status == http.StatusRequestEntityTooLarge:
		return "prompt_too_long"
	default:
		return "unavailable"
	}
}

func (g *Handler) Serve(w http.ResponseWriter, r *http.Request, snap *config.Snapshot, ingress codec.IngressInfo, raw []byte, policy *config.RoutePolicy) bool {
	enabled := policy.Advisor == nil || policy.Advisor.Enabled
	var mode string
	if policy.Advisor != nil {
		mode = policy.Advisor.ContextMode
	}
	turn, err := parseAdvisorTurn(raw, enabled, mode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "invalid advisor request")
		return true
	}
	if turn == nil {
		return false
	}
	if !enabled {
		turn.clearAdvisorChoice()
		body := turn.requestBody()
		if int64(len(body)) > g.MaxBody {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request exceeds body limit")
			return true
		}
		g.Executor.ServeHTTP(w, r, snap, ingress, body)
		return true
	}
	route := advisorTargetRoute(snap, policy, turn.model)
	output := &advisorOutput{writer: w, stream: ingress.Stream}
	ingress.Stream = true
	ingress.RouteOverride = ""
	for attempt := 0; attempt <= turn.maxUses; attempt++ {
		body := turn.roundBody()
		if len(body) == 0 || int64(len(body)) > g.MaxBody {
			output.fail(http.StatusRequestEntityTooLarge, "Advisor continuation exceeds request body limit")
			return true
		}
		round, err := g.readAdvisorRound(r, snap, ingress, body, output)
		if err != nil {
			if !errors.Is(err, errAdvisorResponseForwarded) && r.Context().Err() == nil {
				output.fail(http.StatusBadGateway, "Advisor turn was interrupted")
			}
			return true
		}
		advised, externalTool, err := turn.finishRound(round, output, func(input json.RawMessage, before []map[string]any) advisorReply {
			if route == "" {
				return advisorReply{code: "model_not_found"}
			}
			return g.askAdvisor(r.Context(), snap, ingress.Profile, route, turn, input, before, r.Header, ingress.SessionHint)
		})
		if err != nil || r.Context().Err() != nil {
			return true
		}
		exhausted := round.stop == "max_tokens"
		if turn.maxTokens > 0 {
			turn.maxTokens -= round.usage["output_tokens"]
			exhausted = exhausted || turn.maxTokens <= 0
			if !exhausted {
				turn.body["max_tokens"] = mustAdvisorJSON(turn.maxTokens)
			}
		}
		if !advised || externalTool || exhausted || attempt == turn.maxUses {
			stop := round.stop
			if advised && !externalTool && exhausted {
				stop = "max_tokens"
			} else if advised && !externalTool && stop == "tool_use" {
				stop = "end_turn"
			}
			_ = output.finish(stop)
			return true
		}
	}
	return true
}
