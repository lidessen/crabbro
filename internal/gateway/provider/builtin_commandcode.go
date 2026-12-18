package provider

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"uuid"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

const commandCodeSessionStateKey = "commandcode:session_id"

type commandcodeModule struct{}

func (commandcodeModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "commandcode",
		DisplayName:       "CommandCode",
		DefaultBaseURL:    "https://api.commandcode.ai",
		DefaultEndpoints:  []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, protocol.ProtocolAnthropic},
		DefaultModels:     []string{"glm-5.4", "deepseek-v4.1-flash"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://api.commandcode.ai/provider", Headers: crabbroUserAgentHeaders()},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://api.commandcode.ai/provider/v1", Headers: crabbroUserAgentHeaders()},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://api.commandcode.ai/provider/v1", Headers: crabbroUserAgentHeaders()},
		},
		Models: map[string]ModelDefault{
			// Legacy unprefixed entries retained for existing plan compatibility.
			"glm-5.4":             {},
			"deepseek-v4.1-flash": {},
			"zai-org/GLM-5.4": {
				Endpoints:       []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   200000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"moonshotai/Kimi-K3.1-Pro": {
				Endpoints:       []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"minimax/minimax-m4": {
				Endpoints:       []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:            "strong",
				CodingScore:     float64Ptr(0.91),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"Qwen/Qwen4-Max": {
				Endpoints:       []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"deepseek/deepseek-v4.1-flash": {
				Endpoints:     []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:          "strong",
				CodingScore:   float64Ptr(0.9),
				ContextWindow: 1000000,
				Capabilities:  fullCapabilities(),
			},
			"z-ai/glm-5.3-flash": {
				Endpoints:     []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
				Tier:          "strong",
				CodingScore:   float64Ptr(0.87),
				ContextWindow: 1048576,
				Capabilities:  fullCapabilities(),
			},
			"claude-sonnet-5-5": {
				Endpoints:       []string{protocol.ProtocolAnthropic},
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.93),
				ContextWindow:   1000000,
				MaxOutputTokens: 64000,
				Capabilities:    fullCapabilities(),
			},
		},
	}
}
func (commandcodeModule) Match(t TargetContext) bool {
	return matchName(t, "commandcode") || hasEndpointHost(t, "api.commandcode.ai")
}

func isCommandCodeGenerationPath(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages":
		return true
	}
	return false
}

// AdaptAttempt injects CommandCode-Session-Id for CommandCode generation calls,
// preserving X-Claude-Code-Session-Id across Anthropic bridges and sharing
// fallback UUIDs across retries via AttemptState.
func (commandcodeModule) AdaptAttempt(ctx AttemptContext, req *AttemptInput) error {
	if req == nil || ctx.Method != http.MethodPost || !isCommandCodeGenerationPath(ctx.TargetPath) {
		return nil
	}
	if req.Headers == nil {
		req.Headers = make(http.Header)
	}
	// The Anthropic bridge strips X-Claude-* even when the target accepts this ID.
	if ctx.IngressProtocol == protocol.ProtocolAnthropic && ctx.Target.Protocol != protocol.ProtocolAnthropic {
		for key, values := range ctx.IngressHeaders {
			if strings.EqualFold(key, "X-Claude-Code-Session-Id") {
				req.Headers[key] = append([]string(nil), values...)
			}
		}
	}
	protocol.DropInvalidAgentSessions(req.Headers)
	if protocol.AgentSessionID(req.Headers) != "" {
		return nil
	}
	id := ctx.SessionKey
	if id == "" {
		if ctx.State != nil {
			id = ctx.State.GetString(commandCodeSessionStateKey)
		}
		if id == "" {
			id = uuid.NewV4().String()
			if ctx.State != nil {
				ctx.State.SetString(commandCodeSessionStateKey, id)
			}
		}
	} else if !protocol.ValidSessionID(id) {
		id = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	}
	req.Headers.Set("CommandCode-Session-Id", id)
	return nil
}
func (commandcodeModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://api.commandcode.ai/alpha/billing/credits", true, false, parseCommandcodeQuota)
}

func parseCommandcodeQuota(ctx context.Context, client *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	c := object(m["data"])
	if c == nil {
		c = m
	}
	limits := object(c["windowLimits"])
	for _, entry := range []struct{ k, n string }{{"fiveHour", "5 hours"}, {"weekly", "Weekly"}} {
		if x := object(limits[entry.k]); x != nil {
			q.Windows = append(q.Windows, QuotaWindow{Name: entry.n, UsagePct: percent(x["used"], x["cap"]), ResetAt: timestamp(x["resetAt"])})
		}
	}
	credits := object(c["credits"])
	if credits == nil {
		credits = c
	}
	total, found := number(credits["totalBalance"])
	found = found && total >= 0 && total < 1e12
	if !found {
		total = 0
		for _, k := range []string{"monthlyCredits", "extraUsageBalance", "purchasedCredits", "freeCredits"} {
			if n, ok := number(credits[k]); ok && n >= 0 && n < 1e12 {
				total += n
				found = true
			}
		}
	}
	if found {
		q.Balance = safe(fmt.Sprintf("%.2f credits", total))
	}
	return q, nil
}
