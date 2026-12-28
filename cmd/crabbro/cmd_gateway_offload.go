package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/claudecfg"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
)

const offloadCreate = "crabbro rules create examples/rules/claude-code-offload.yaml --name claude-code-offload --priority 100"
const offloadUsage = "usage: crabbro gateway offload [status [--pretty]|setup-claude|enable [rule-id]|disable [rule-id]]"

type offloadRule struct {
	ID              shared.RuleID `json:"id"`
	Name            string        `json:"name"`
	Source          string        `json:"source,omitempty"`
	Enabled         bool          `json:"enabled"`
	Host            string        `json:"host"`
	Match           string        `json:"match"`
	Protocol        string        `json:"protocol"`
	Targets         []string      `json:"targets"`
	UsesClaude      bool          `json:"usesClaude"`
	HostAllowed     bool          `json:"hostAllowed"`
	HostDenied      bool          `json:"hostDenied"`
	TargetsResolved bool          `json:"targetsResolved"`
}
type offloadMITM struct {
	Known bool `json:"known"`
	shared.MITMStatusResponse
}
type offloadStatus struct {
	Ready          bool             `json:"ready"`
	ProxyAddr      string           `json:"proxyAddr"`
	GatewayEnabled bool             `json:"gatewayEnabled"`
	GatewayAddr    string           `json:"gatewayAddr"`
	MITM           offloadMITM      `json:"mitm"`
	Rules          []offloadRule    `json:"rules"`
	ClaudeCode     claudecfg.Status `json:"claudeCode"`
	Issues         []string         `json:"issues"`
	NextSteps      []string         `json:"nextSteps"`
}

func offloadFetch(cfg *clientConfig, path string, dst any) error {
	raw, err := gatewayFetch(cfg, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
func offloadStages(stages []rule.Stage, out *[]rule.Stage) {
	for _, st := range stages {
		if st.Uses == "crabbro.gateway-offload" {
			*out = append(*out, st)
		}
		if st.Select != nil {
			for _, c := range st.Select.Cases {
				offloadStages(c.Pipeline, out)
			}
			if st.Select.Default != nil {
				offloadStages(st.Select.Default.Pipeline, out)
			}
		}
	}
}
func parseOffload(r *shared.Rule) (offloadRule, bool) {
	var o offloadRule
	if r == nil {
		return o, false
	}
	doc, err := rule.ParseYAML(r.Script)
	if err != nil || (doc.Request == nil && doc.Frame == nil) {
		return o, false
	}
	var stages []rule.Stage
	if doc.Request != nil {
		offloadStages(doc.Request.Pipeline, &stages)
	}
	if doc.Frame != nil {
		offloadStages(doc.Frame.Pipeline, &stages)
	}
	if len(stages) == 0 {
		return o, false
	}
	o = offloadRule{ID: r.ID, Name: r.Name, Source: r.Source, Enabled: r.Enabled, Targets: []string{}, TargetsResolved: true}
	if m := doc.On.Request; m != nil {
		o.Host = m.Host
		path := m.Path
		if path == "" {
			path = m.PathPrefix
		}
		o.Match = strings.TrimSpace(strings.Join([]string{m.Method, m.Host, path}, " "))
	}
	addTarget := func(target string) {
		if target != "" && !slices.Contains(o.Targets, target) {
			o.Targets = append(o.Targets, target)
		}
	}
	for _, st := range stages {
		protoName, _ := st.With["protocol"].(string)
		if o.Protocol == "" {
			o.Protocol = protoName
		}
		if protoName == "anthropic-messages" && (o.Host == "" || strings.EqualFold(o.Host, "api.anthropic.com")) {
			o.UsesClaude = true
		}
		if groups, ok := st.With["modelOverrides"].([]any); ok {
			for _, group := range groups {
				if m, ok := group.(map[string]any); ok {
					if target, ok := m["target"].(string); ok {
						addTarget(target)
					}
				}
			}
		} else {
			if target, ok := st.With["model"].(string); ok {
				addTarget(target)
			}
			if modelMap, ok := st.With["modelMap"].(map[string]any); ok {
				keys := make([]string, 0, len(modelMap))
				for k := range modelMap {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if target, ok := modelMap[k].(string); ok {
						addTarget(target)
					}
				}
			}
		}
	}
	return o, true
}

func offloadMatchesRouteModel(patterns []string, target string) bool {
	norm := protocol.NormalizeModelName(target)
	for _, pat := range patterns {
		if pat == "*" || pat == target || offloadWildcardMatch(pat, target) || (norm != "" && offloadWildcardMatch(pat, norm)) {
			return true
		}
	}
	return false
}

func offloadWildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]):
			pi++
			si++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx >= 0:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
func offloadRules(cfg *clientConfig) ([]offloadRule, error) {
	var list shared.ListRulesResponse
	if err := offloadFetch(cfg, "/v1/rules", &list); err != nil {
		return nil, err
	}
	result := []offloadRule{}
	for _, r := range list.Rules {
		if o, ok := parseOffload(r); ok {
			result = append(result, o)
		}
	}
	return result, nil
}
func buildGatewayOffloadStatus(cfg *clientConfig, home string) (offloadStatus, error) {
	out := offloadStatus{Rules: []offloadRule{}, Issues: []string{}, NextSteps: []string{}}
	var st shared.StatusResponse
	if err := offloadFetch(cfg, "/v1/status", &st); err != nil {
		return out, err
	}
	out.ProxyAddr = st.ProxyAddr
	out.GatewayAddr = st.GatewayAddr
	out.GatewayEnabled = st.GatewayEnabled
	out.MITM.Known = offloadFetch(cfg, "/v1/mitm/status", &out.MITM.MITMStatusResponse) == nil
	out.MITM.Enabled = st.MITMEnabled
	var err error
	out.Rules, err = offloadRules(cfg)
	if err != nil {
		return out, err
	}
	var routes shared.GatewayRouteListResponse
	var plans shared.GatewayPlanListResponse
	if st.GatewayEnabled {
		if err = offloadFetch(cfg, "/v1/gateway/routes", &routes); err != nil {
			return out, err
		}
		if err = offloadFetch(cfg, "/v1/gateway/plans", &plans); err != nil {
			return out, err
		}
	}
	if home == "" {
		out.ClaudeCode = claudecfg.InspectDefault(st.ProxyAddr)
	} else {
		out.ClaudeCode = claudecfg.Inspect(home, st.ProxyAddr)
	}
	if !st.GatewayEnabled {
		out.Issues = append(out.Issues, "gateway is disabled")
		out.NextSteps = append(out.NextSteps, "Start crabbrod without --gateway-addr=off")
	}
	if len(out.Rules) == 0 {
		out.Issues = append(out.Issues, "no gateway offload rules installed")
		out.NextSteps = append(out.NextSteps, offloadCreate)
	}
	enabled, usesClaude, unresolved := false, false, false
	for i := range out.Rules {
		r := &out.Rules[i]
		usesClaude = usesClaude || r.UsesClaude
		if out.MITM.Known && r.Host != "" {
			for _, p := range out.MITM.AllowPatterns {
				r.HostAllowed = r.HostAllowed || mitm.HostMatches(r.Host, p)
			}
			for _, p := range out.MITM.DenyPatterns {
				r.HostDenied = r.HostDenied || mitm.HostMatches(r.Host, p)
			}
		}
		for _, target := range r.Targets {
			if target == "" || strings.Contains(target, "${{") {
				continue
			}
			found := false
			for _, route := range routes.Routes {
				if route.Enabled && (route.ID == target || offloadMatchesRouteModel(route.Models, target)) {
					found = true
				}
			}
			planID, model, ok := strings.Cut(target, "/")
			if ok && model != "" {
				for _, p := range plans.Plans {
					if p.Enabled && p.DirectEnabled && len(p.DirectProfiles) == 0 && p.ID == planID && slices.Contains(p.Models, model) {
						found = true
					}
				}
			}
			if !found {
				r.TargetsResolved = false
			}
		}
		if !r.Enabled {
			continue
		}
		enabled = true
		if r.Host != "" && out.MITM.Known && (r.HostDenied || !r.HostAllowed) {
			if r.HostDenied {
				out.Issues = append(out.Issues, "offload host "+r.Host+" is denied by MITM")
				out.NextSteps = append(out.NextSteps, "Remove "+r.Host+" from the MITM deny list")
			} else {
				out.Issues = append(out.Issues, "offload host "+r.Host+" is not allowed by MITM")
				out.NextSteps = append(out.NextSteps, "crabbro mitm allow add "+r.Host)
			}
		}
		unresolved = unresolved || !r.TargetsResolved
	}
	if len(out.Rules) > 0 && !enabled {
		out.Issues = append(out.Issues, "all offload rules are disabled")
		if out.Rules[0].Source == "gateway-plan" {
			out.NextSteps = append(out.NextSteps, "Enable offload in the gateway plan YAML")
		} else {
			out.NextSteps = append(out.NextSteps, "crabbro gateway offload enable "+string(out.Rules[0].ID))
		}
	}
	if !st.MITMEnabled {
		out.Issues = append(out.Issues, "HTTPS interception (MITM) is disabled")
		out.NextSteps = append(out.NextSteps, "crabbro mitm enable")
	}
	if unresolved {
		out.Issues = append(out.Issues, "offload rule targets do not match an enabled gateway route or direct plan")
	}
	if usesClaude && !out.ClaudeCode.Configured {
		out.Issues = append(out.Issues, out.ClaudeCode.Detail)
		out.NextSteps = append(out.NextSteps, "crabbro gateway offload setup-claude")
	}
	out.Ready = st.GatewayEnabled && enabled && st.MITMEnabled && len(out.Issues) == 0
	return out, nil
}
func gatewayOffload(cfg *clientConfig, args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	} else if args[0] == "--pretty" {
		args = append([]string{"status"}, args...)
	}
	switch args[0] {
	case "status":
		if len(args) > 2 || (len(args) == 2 && args[1] != "--pretty") {
			return fmt.Errorf("%s", offloadUsage)
		}
		out, err := buildGatewayOffloadStatus(cfg, "")
		if err != nil {
			return err
		}
		if len(args) == 1 {
			b, err := json.Marshal(out)
			if err != nil {
				return err
			}
			fmt.Println(string(b))
			return nil
		}
		check := func(ok bool, label, detail string) {
			mark := "[!]"
			if ok {
				mark = "[ok]"
			}
			fmt.Printf("%s %s: %s\n", mark, label, detail)
		}
		check(out.GatewayEnabled, "Gateway", out.GatewayAddr)
		mitmDetail := "enabled"
		if !out.MITM.Enabled {
			mitmDetail = "disabled"
		} else if !out.MITM.Known {
			mitmDetail = "enabled (host policy unknown)"
		}
		check(out.MITM.Enabled, "MITM", mitmDetail)
		rulesOK := true
		hasEnabled := false
		claudeUsed := false
		for _, r := range out.Rules {
			claudeUsed = claudeUsed || r.UsesClaude
			if r.Enabled {
				hasEnabled = true
				rulesOK = rulesOK && r.TargetsResolved && (!out.MITM.Known || r.Host == "" || (r.HostAllowed && !r.HostDenied))
			}
		}
		check(hasEnabled && rulesOK, "Offload rules", fmt.Sprintf("%d installed", len(out.Rules)))
		detail := out.ClaudeCode.Detail
		if !claudeUsed {
			detail = "not required"
		} else if out.ClaudeCode.Configured {
			detail = "configured"
		}
		check(!claudeUsed || out.ClaudeCode.Configured, "Claude Code", detail)
		for _, issue := range out.Issues {
			fmt.Println("  " + issue)
		}
		if len(out.NextSteps) > 0 {
			fmt.Println("Next steps:")
			for _, s := range out.NextSteps {
				fmt.Println("  " + s)
			}
		}
		return nil
	case "setup-claude":
		if len(args) != 1 {
			return fmt.Errorf("%s", offloadUsage)
		}
		if err := claudecfg.Setup(context.Background(), cfg.apiClient()); err != nil {
			return err
		}
		fmt.Println("Claude Code proxy, Worker model, and separate Auto mode classifier requests configured. Restart Claude Code to apply.")
		if rules, err := offloadRules(cfg); err == nil {
			enabled := false
			for _, r := range rules {
				enabled = enabled || r.Enabled
			}
			if !enabled {
				if len(rules) == 0 {
					fmt.Println("Note: no enabled offload rule found. Create one with: " + offloadCreate)
				} else {
					fmt.Println("Note: no enabled offload rule found. Enable one with: crabbro gateway offload enable " + string(rules[0].ID))
				}
			}
		}
		return nil
	case "enable", "disable":
		if len(args) > 2 {
			return fmt.Errorf("%s", offloadUsage)
		}
		rules, err := offloadRules(cfg)
		if err != nil {
			return err
		}
		id := ""
		if len(args) == 2 {
			id = args[1]
			for _, r := range rules {
				if string(r.ID) == id && r.Source == "gateway-plan" {
					return fmt.Errorf("rule %q is managed by a gateway plan; edit the plan YAML instead", id)
				}
			}
		} else {
			if len(rules) == 0 {
				return fmt.Errorf("no offload rules found; create one with: %s", offloadCreate)
			}
			if len(rules) > 1 {
				ids := []string{}
				for _, r := range rules {
					ids = append(ids, string(r.ID))
				}
				return fmt.Errorf("multiple offload rules found (%s); pass <rule-id>", strings.Join(ids, ", "))
			}
			if rules[0].Source == "gateway-plan" {
				return fmt.Errorf("rule %q is managed by a gateway plan; edit the plan YAML instead", rules[0].ID)
			}
			id = string(rules[0].ID)
		}
		body, _ := json.Marshal(shared.ToggleRuleRequest{Enabled: args[0] == "enable"})
		return printAPI(cfg, http.MethodPost, "/v1/rules/"+url.PathEscape(id)+"/toggle", bytes.NewReader(body))
	default:
		return fmt.Errorf("%s", offloadUsage)
	}
}
