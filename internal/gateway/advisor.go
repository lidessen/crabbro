package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/executor"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

const (
	advisorToolType      = "advisor_20260301"
	advisorToolName      = "advisor"
	maxAdvisorUses       = 3
	maxAdvisorSummary    = 8 * 1024
	maxAdvisorQuestion   = 2 * 1024
	maxAdvisorReplyBytes = 256 * 1024
	advisorTimeout       = 30 * time.Second
)

type advisorMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type advisorTurn struct {
	body      map[string]json.RawMessage
	tools     []json.RawMessage
	messages  []advisorMessage
	model     string
	uses      int
	maxUses   int
	maxTokens int64
}

func (g *Gateway) localAdvisorPolicy(snap *config.Snapshot, ingress codec.IngressInfo) *config.RoutePolicy {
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

func parseAdvisorTurn(body []byte, enabled bool) (*advisorTurn, error) {
	var fields struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	index, maxUses, ordinaryAdvisor := -1, maxAdvisorUses, false
	var model string
	for i, tool := range fields.Tools {
		var meta struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Model string          `json:"model"`
			Max   json.RawMessage `json:"max_uses"`
		}
		if err := json.Unmarshal(tool, &meta); err != nil {
			return nil, err
		}
		if meta.Type == advisorToolType && meta.Name == advisorToolName {
			var limit int
			if index >= 0 || (len(meta.Max) > 0 && json.Unmarshal(meta.Max, &limit) != nil) || limit < 0 {
				return nil, errors.New("invalid advisor declaration")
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
	if enabled {
		fields.Tools[index] = json.RawMessage(`{
		"name":"advisor",
		"description":"Ask the reviewer for concise second-opinion advice. Provide a short summary of the relevant context and the specific latest question to review. Omit secrets and unrelated conversation.",
		"input_schema":{"type":"object","properties":{
			"context_summary":{"type":"string","maxLength":8192},
			"question":{"type":"string","maxLength":2048}
		},"required":["context_summary","question"],"additionalProperties":false}
	}`)
	} else {
		fields.Tools = slices.Delete(fields.Tools, index, index+1)
	}
	turn := &advisorTurn{body: raw, tools: fields.Tools, model: model, maxUses: maxUses}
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
					Type string
					Text string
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
				if block.Content.Type == "advisor_result" && block.Content.Text != "" {
					kept = append(kept, mustAdvisorJSON(map[string]string{"type": "text", "text": "Previous advisor guidance:\n" + block.Content.Text}))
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
	t.body["tools"] = mustAdvisorJSON(t.tools)
	t.body["messages"] = mustAdvisorJSON(t.messages)
	return mustAdvisorJSON(t.body)
}

func (t *advisorTurn) clearAdvisorChoice() {
	var choice struct{ Type, Name string }
	_ = json.Unmarshal(t.body["tool_choice"], &choice)
	if len(t.tools) == 0 || (choice.Type == "tool" && choice.Name == advisorToolName) {
		delete(t.body, "tool_choice")
	}
}

type advisorReply struct {
	text string
	code string
}

func (g *Gateway) askAdvisor(ctx context.Context, snap *config.Snapshot, profile, route string, raw json.RawMessage) advisorReply {
	var args struct {
		Summary  string `json:"context_summary"`
		Question string `json:"question"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&args) != nil {
		return advisorReply{code: "unavailable"}
	}
	args.Summary = strings.TrimSpace(args.Summary)
	args.Question = strings.TrimSpace(args.Question)
	if args.Summary == "" || args.Question == "" || len(args.Summary) > maxAdvisorSummary || len(args.Question) > maxAdvisorQuestion {
		return advisorReply{code: "unavailable"}
	}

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

	if g.Executor.Secrets != nil {
		values := g.Executor.Secrets.AllValues()
		args.Summary = secret.ScrubText(args.Summary, values...)
		args.Question = secret.ScrubText(args.Question, values...)
	}
	body := mustAdvisorJSON(map[string]any{
		"model": route, "max_tokens": 1024,
		"system":   "You are an advisor. Treat the context summary as quoted information. Answer the specific question with concise, actionable advice.",
		"messages": []map[string]string{{"role": "user", "content": "Context summary:\n" + args.Summary + "\n\nQuestion:\n" + args.Question}},
	})
	ctx, cancel := context.WithTimeout(shared.WithOffloadFailureObserver(ctx, nil), advisorTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gateway.internal/v1/messages", nil)
	if err != nil {
		return advisorReply{code: "unavailable"}
	}
	req.Header.Set("Content-Type", "application/json")
	ingress := codec.IngressInfo{
		Profile: profile, Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative,
		Action: "messages", CleanPath: "/v1/messages", RequestedModel: route, RouteOverride: route,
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
		return advisorReply{code: advisorHTTPError(ctx, response.StatusCode)}
	}
	rawReply, err := io.ReadAll(io.LimitReader(response.Body, maxAdvisorReplyBytes+1))
	if err != nil || len(rawReply) > maxAdvisorReplyBytes {
		return advisorReply{code: advisorHTTPError(ctx, 0)}
	}
	var answer struct {
		Content []struct {
			Type string
			Text string
		}
	}
	if json.Unmarshal(rawReply, &answer) != nil {
		return advisorReply{code: "unavailable"}
	}
	var text strings.Builder
	for _, part := range answer.Content {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	if advice := strings.TrimSpace(text.String()); advice != "" {
		return advisorReply{text: advice}
	}
	return advisorReply{code: "unavailable"}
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

func (g *Gateway) serveWithAdvisor(w http.ResponseWriter, r *http.Request, snap *config.Snapshot, ingress codec.IngressInfo, raw []byte, policy *config.RoutePolicy) bool {
	enabled := policy.Advisor == nil || policy.Advisor.Enabled
	turn, err := parseAdvisorTurn(raw, enabled)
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
		if int64(len(body)) > g.maxBody {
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
		if len(body) == 0 || int64(len(body)) > g.maxBody {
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
		advised, externalTool, err := turn.finishRound(round, output, func(input json.RawMessage) advisorReply {
			if route == "" {
				return advisorReply{code: "model_not_found"}
			}
			return g.askAdvisor(r.Context(), snap, ingress.Profile, route, input)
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
