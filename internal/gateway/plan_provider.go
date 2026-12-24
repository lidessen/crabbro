package gateway

import (
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

var exactOfficialProviderHosts = map[string]string{
	"api.anthropic.com":                  "anthropic",
	"api.openai.com":                     "openai",
	"generativelanguage.googleapis.com":  "google",
	"aiplatform.googleapis.com":          "vertex",
	"api.deepseek.com":                   "deepseek",
	"ai-gateway.vercel.sh":               "vercel",
	"api.kimi.com":                       "kimi",
	"api.minimaxi.com":                   "minimax",
	"api.minimax.io":                     "minimax",
	"open.bigmodel.cn":                   "zhipu",
	"opencode.ai":                        "opencode",
	"api.commandcode.ai":                 "commandcode",
	"zenmux.ai":                          "zenmux",
	"api.typesafe.ai":                    "typesafe",
}

var (
	bedrockHostRe = regexp.MustCompile(`^(?:bedrock-runtime(?:-fips)?\.(?:(?:us|eu|ap|sa|ca|me|af|il|mx)-(?:(?:north|south)(?:east|west)|north|south|east|west|central)-[1-9]|us-gov-(?:east|west)-[1-9])\.amazonaws\.com|bedrock-runtime\.cn-(?:north|northwest)-[1-9]\.amazonaws\.com\.cn)$`)
	vertexHostRe  = regexp.MustCompile(`^(?:us|europe|asia|australia|southamerica|northamerica|me|africa)-(?:(?:north|south)(?:east|west)|north|south|east|west|central)[1-9][0-9]?-aiplatform\.googleapis\.com$`)
	xiaomiHostRe  = regexp.MustCompile(`^token-plan-[a-z]{2,4}\.xiaomimimo\.com$`)
	dnsHostRe     = regexp.MustCompile(`^[a-z0-9.-]+$`)
)

// resolvePlanStatusProvider returns a sanitized provider identifier for UI status views
// without ever exposing raw upstream URLs or credentials.
//
// Resolution order:
//  1. Explicit plan.Provider metadata when configured.
//  2. Strict official HTTPS endpoint-host agreement across all configured endpoints.
//     Any missing, non-HTTPS, credentialed, IP, unknown, spoofed, or conflicting
//     endpoint yields "" so custom/mixed plans are never misclassified.
func resolvePlanStatusProvider(p *config.Plan) string {
	if p == nil {
		return ""
	}
	if prov := strings.ToLower(strings.TrimSpace(p.Provider)); prov != "" {
		return prov
	}
	if len(p.Endpoints) == 0 {
		return ""
	}
	var agreed string
	for _, ep := range p.Endpoints {
		if ep == nil {
			return ""
		}
		host := parseOfficialEndpointHost(ep.BaseURL)
		if host == "" {
			return ""
		}
		matched := matchOfficialEndpointHost(host)
		if matched == "" {
			return ""
		}
		if agreed == "" {
			agreed = matched
		} else if agreed != matched {
			return ""
		}
	}
	return agreed
}

func parseOfficialEndpointHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, `\`) {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return ""
	}
	rawHost := strings.ToLower(u.Hostname())
	if rawHost == "" || strings.ContainsAny(rawHost, "[:") || strings.Contains(rawHost, "..") {
		return ""
	}
	host := strings.TrimSuffix(rawHost, ".")
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return ""
	}
	if net.ParseIP(host) != nil {
		return ""
	}
	if !dnsHostRe.MatchString(host) {
		return ""
	}
	return host
}

func matchOfficialEndpointHost(host string) string {
	if prov, ok := exactOfficialProviderHosts[host]; ok {
		return prov
	}
	if bedrockHostRe.MatchString(host) {
		return "bedrock"
	}
	if vertexHostRe.MatchString(host) {
		return "vertex"
	}
	if xiaomiHostRe.MatchString(host) {
		return "xiaomi"
	}
	return ""
}
