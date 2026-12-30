package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

func crabbroUserAgentHeaders() map[string]string {
	return map[string]string{"User-Agent": "crabbro-gateway/1.0"}
}

var openaiModule = SpecModule{ProviderSpec{
	ID:                "openai",
	DisplayName:       "OpenAI",
	DefaultBaseURL:    "https://api.openai.com/v1",
	DefaultEndpoints:  []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
	PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}, {Kind: OAuthSIWC}},
	Endpoints: map[string]EndpointDefault{
		protocol.ProtocolOpenAIChat:      {BaseURL: "https://api.openai.com/v1"},
		protocol.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1"},
		protocol.ProtocolOpenAIDecisions: {BaseURL: "https://api.openai.com/v1"},
	},
}}

type anthropicProvider struct{}

func (anthropicProvider) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "anthropic",
		DisplayName:       "Anthropic",
		DefaultBaseURL:    "https://api.anthropic.com",
		DefaultEndpoints:  []string{protocol.ProtocolAnthropic},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic: {BaseURL: "https://api.anthropic.com", APIVersion: "2023-06-01"},
		},
		Quirks: ProviderQuirks{NativeAnthropic: true},
	}
}

func (anthropicProvider) Match(t TargetContext) bool {
	return hasEndpointHost(t, "api.anthropic.com")
}

var anthropicModule Module = anthropicProvider{}

var googleModule = SpecModule{ProviderSpec{
	ID:                "google",
	DisplayName:       "Google",
	DefaultBaseURL:    "https://generativelanguage.googleapis.com",
	DefaultEndpoints:  []string{protocol.ProtocolGemini},
	PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
	Endpoints: map[string]EndpointDefault{
		protocol.ProtocolGemini:          {BaseURL: "https://generativelanguage.googleapis.com/v1beta"},
		protocol.ProtocolGeminiDecisions: {BaseURL: "https://generativelanguage.googleapis.com/v1beta"},
	},
}}

var typesafeModule = SpecModule{ProviderSpec{
	ID:                "typesafe",
	DisplayName:       "TypeSafe",
	DefaultBaseURL:    "https://api.typesafe.ai",
	DefaultEndpoints:  []string{protocol.ProtocolTypeSafeJev},
	PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
	Endpoints: map[string]EndpointDefault{
		protocol.ProtocolTypeSafeJev: {BaseURL: "https://api.typesafe.ai/v1"},
	},
}}

func matchName(t TargetContext, name string) bool {
	return strings.Contains(strings.ToLower(t.PlanID+" "+t.CredentialRef), name)
}

func hasEndpointHost(t TargetContext, host string) bool {
	if t.BaseURL != "" {
		return urlHostnameEqual(t.BaseURL, host)
	}
	for _, raw := range t.Endpoints {
		if urlHostnameEqual(raw, host) {
			return true
		}
	}
	return false
}

func urlHostnameEqual(raw, host string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(u.Hostname(), host)
}

type deepseekModule struct{}

func (deepseekModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "deepseek",
		DisplayName:       "DeepSeek",
		DefaultBaseURL:    "https://api.deepseek.com",
		DefaultEndpoints:  []string{protocol.ProtocolOpenAIChat},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://api.deepseek.com/anthropic"},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://api.deepseek.com/v1"},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://api.deepseek.com/v1"},
		},
	}
}
func (deepseekModule) Match(t TargetContext) bool { return matchName(t, "deepseek") }
func (deepseekModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://api.deepseek.com/user/balance", true, false, parseDeepseekQuota)
}

type vercelModule struct{}

func (vercelModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "vercel",
		DisplayName:       "Vercel",
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://ai-gateway.vercel.sh", Headers: crabbroUserAgentHeaders()},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://ai-gateway.vercel.sh/v1", Headers: crabbroUserAgentHeaders()},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://ai-gateway.vercel.sh/v1", Headers: crabbroUserAgentHeaders()},
		},
	}
}
func (vercelModule) Match(t TargetContext) bool { return matchName(t, "vercel") }
func (vercelModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://ai-gateway.vercel.sh/v1/credits", true, false, parseVercelQuota)
}

func parseVercelQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	// m["balance"] is the cash balance; the token pass is a separate
	// prepaid allowance. Both can coexist, and the token pass must not
	// be dropped just because a balance exists.
	if v, ok := number(m["balance"]); ok && v >= 0 && v < 1e12 {
		q.Balance = safe(fmt.Sprintf("$%.2f", v))
	}
	if tp := object(m["token_pass"]); tp != nil {
		w := QuotaWindow{Name: "Token Pass", ResetAt: timestamp(tp["resets_at"])}
		// Vercel reports either limit (generic) or granted (live Token Pass).
		capVal, hasCap := number(tp["limit"])
		if !hasCap || capVal <= 0 {
			capVal, hasCap = number(tp["granted"])
		}
		// Usage percentage, most exact first: explicit used/cap,
		// then cap-remaining, and when the payload reports only the
		// remaining credit, surface it as a sanitized note instead of
		// guessing a percentage or overwriting the cash Balance.
		if used, ok := number(tp["used"]); ok && hasCap && capVal > 0 {
			w.UsagePct = percent(used, capVal)
		}
		if w.UsagePct == nil && hasCap && capVal > 0 {
			if rem, ok := number(tp["remaining"]); ok && rem >= 0 && rem <= capVal {
				w.UsagePct = percent(capVal-rem, capVal)
			}
		}
		if w.UsagePct == nil {
			if rem, ok := number(tp["remaining"]); ok && rem >= 0 && rem < 1e12 {
				w.Note = safe(fmt.Sprintf("$%.2f remaining", rem))
			}
		} else if _, hasGranted := number(tp["granted"]); hasGranted {
			if rem, ok := number(tp["remaining"]); ok && rem >= 0 && rem < 1e12 && hasCap && capVal > 0 && capVal < 1e12 {
				w.Note = safe(fmt.Sprintf("$%.2f of $%.2f remaining", rem, capVal))
			}
		}
		q.Windows = append(q.Windows, w)
		if q.ResetAt == nil {
			q.ResetAt = w.ResetAt
		}
	}
	return q, nil
}

func parseDeepseekQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	items, _ := m["balance_infos"].([]any)
	if len(items) > 0 {
		x := object(items[0])
		currency, _ := x["currency"].(string)
		if !regexp.MustCompile(`^[A-Z]{3}$`).MatchString(currency) {
			currency = ""
		}
		if n, ok := number(x["total_balance"]); ok && currency != "" && n >= 0 && n < 1e12 {
			q.Balance = safe(fmt.Sprintf("%s %.2f", currency, n))
		}
	}
	return q, nil
}
