package config

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
	"go.yaml.in/yaml/v4"
)

type PlanOffloadSpec struct {
	ID                     string                     `yaml:"id,omitempty" json:"id,omitempty"`
	Enabled                *bool                      `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Name                   string                     `yaml:"name,omitempty" json:"name,omitempty"`
	Priority               int                        `yaml:"priority,omitempty" json:"priority,omitempty"`
	FailureMode            string                     `yaml:"failureMode,omitempty" json:"failureMode,omitempty"`
	Protocol               string                     `yaml:"protocol" json:"protocol"`
	Match                  *PlanOffloadMatch          `yaml:"match,omitempty" json:"match,omitempty"`
	Model                  string                     `yaml:"model,omitempty" json:"model,omitempty"`
	ModelOverrides         []PlanOffloadModelOverride `yaml:"modelOverrides,omitempty" json:"modelOverrides,omitempty"`
	ClientModels           []string                   `yaml:"clientModels,omitempty" json:"clientModels,omitempty"`
	ModelMap               map[string]string          `yaml:"modelMap,omitempty" json:"modelMap,omitempty"`
	PreserveClientModel    *bool                      `yaml:"preserveClientModel,omitempty" json:"preserveClientModel,omitempty"`
	WebSearchUpstreamModel string                     `yaml:"webSearchUpstreamModel,omitempty" json:"webSearchUpstreamModel,omitempty"`
	FallbackToUpstream     *bool                      `yaml:"fallbackToUpstream,omitempty" json:"fallbackToUpstream,omitempty"`
	FallbackToUpstreamOn   []string                   `yaml:"fallbackToUpstreamOn,omitempty" json:"fallbackToUpstreamOn,omitempty"`
	FallbackUpstreamModel  string                     `yaml:"fallbackUpstreamModel,omitempty" json:"fallbackUpstreamModel,omitempty"`
}
type PlanOffloadMatch struct {
	Method     string `yaml:"method,omitempty" json:"method,omitempty"`
	Host       string `yaml:"host,omitempty" json:"host,omitempty"`
	Path       string `yaml:"path,omitempty" json:"path,omitempty"`
	PathPrefix string `yaml:"pathPrefix,omitempty" json:"pathPrefix,omitempty"`
}
type PlanOffloadModelOverride struct {
	Models []string `yaml:"models" json:"models"`
	Target string   `yaml:"target" json:"target"`
}

var offloadIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// BuildOffloadRules compiles plan entries into validated proxy rules.
func BuildOffloadRules(plan *Plan) ([]*shared.Rule, error) {
	if plan == nil || !plan.IsEnabled() {
		return nil, nil
	}
	if len(plan.Offload) > 16 {
		return nil, fmt.Errorf("too many offload entries")
	}
	var out []*shared.Rule
	seen := map[string]bool{}
	qualify := func(s string) string {
		if !strings.Contains(s, "/") {
			if _, ok := plan.Models[s]; ok {
				return plan.ID + "/" + s
			}
		}
		return s
	}
	for i, spec := range plan.Offload {
		failureMode := spec.FailureMode
		if failureMode == "" {
			failureMode = "fail-closed"
		}
		if failureMode != "fail-open" && failureMode != "fail-closed" {
			return nil, fmt.Errorf("offload[%d]: invalid failureMode %q", i, failureMode)
		}
		id := spec.ID
		if id == "" {
			id = fmt.Sprint(i)
		}
		if !offloadIDPattern.MatchString(id) || seen[id] {
			return nil, fmt.Errorf("offload[%d]: invalid or duplicate id %q", i, id)
		}
		seen[id] = true
		var host, path string
		switch spec.Protocol {
		case "anthropic-messages":
			host, path = "api.anthropic.com", "/v1/messages"
		case "anthropic-count-tokens":
			host, path = "api.anthropic.com", "/v1/messages/count_tokens"
		case "responses":
			host, path = "api.openai.com", "/v1/responses"
		default:
			return nil, fmt.Errorf("offload[%d]: invalid protocol", i)
		}
		match := PlanOffloadMatch{}
		if spec.Match != nil {
			match = *spec.Match
		}
		if match.Method == "" {
			match.Method = "POST"
		}
		if match.Host == "" {
			match.Host = host
		}
		if match.Path == "" && match.PathPrefix == "" {
			match.Path = path
		}
		rid := "plan-" + plan.ID + "-" + id
		if len(rid) > 64 {
			hash := sha256.Sum256([]byte(rid))
			rid = strings.TrimRight(rid[:51], "-") + fmt.Sprintf("-%x", hash[:6])
		}
		enabled := spec.Enabled == nil || *spec.Enabled
		name := spec.Name
		if name == "" {
			name = fmt.Sprintf("Plan %s offload (%s)", plan.ID, id)
		}
		priority := spec.Priority
		if priority == 0 {
			priority = 100
		}
		with := map[string]any{"protocol": spec.Protocol}
		if spec.Model != "" {
			with["model"] = qualify(spec.Model)
		}
		if len(spec.ModelOverrides) > 0 {
			overrides := append([]PlanOffloadModelOverride(nil), spec.ModelOverrides...)
			for j := range overrides {
				overrides[j].Target = qualify(overrides[j].Target)
			}
			with["modelOverrides"] = overrides
		}
		if len(spec.ClientModels) > 0 {
			with["clientModels"] = spec.ClientModels
		}
		if len(spec.ModelMap) > 0 {
			with["modelMap"] = spec.ModelMap
		}
		if spec.PreserveClientModel != nil {
			with["preserveClientModel"] = *spec.PreserveClientModel
		}
		if spec.WebSearchUpstreamModel != "" {
			with["webSearchUpstreamModel"] = spec.WebSearchUpstreamModel
		}
		if spec.FallbackToUpstream != nil {
			with["fallbackToUpstream"] = *spec.FallbackToUpstream
		}
		if len(spec.FallbackToUpstreamOn) > 0 {
			with["fallbackToUpstreamOn"] = spec.FallbackToUpstreamOn
		}
		if spec.FallbackUpstreamModel != "" {
			with["fallbackUpstreamModel"] = spec.FallbackUpstreamModel
		}
		doc := rule.Document{Version: 1, FailureMode: failureMode, ID: rid, Description: name, Priority: priority, Enabled: &enabled, On: rule.On{Request: &rule.RequestMatch{Method: match.Method, Host: match.Host, Path: match.Path, PathPrefix: match.PathPrefix}}, Request: &rule.PhaseDoc{Pipeline: []rule.Stage{{Uses: "crabbro.gateway-offload", With: with}}}}
		b, err := yaml.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("offload[%d]: %w", i, err)
		}
		script := string(b)
		if _, err := rule.ParseYAML(script); err != nil {
			return nil, fmt.Errorf("offload[%d]: %w", i, err)
		}
		if diags := rule.Validate(script, true, nil); len(diags) > 0 {
			return nil, fmt.Errorf("offload[%d]: %s", i, diags[0].Message)
		}
		out = append(out, &shared.Rule{Source: "gateway-plan", ID: shared.RuleID(rid), Name: name, Priority: priority, Enabled: enabled, Script: script, FailureMode: failureMode})
	}
	return out, nil
}

// BuildManagedOffloadRules compiles all enabled plans in a snapshot.
func BuildManagedOffloadRules(snap *Snapshot) ([]*shared.Rule, error) {
	if snap == nil {
		return nil, nil
	}
	plans := snap.AllPlans
	if plans == nil {
		plans = snap.Plans
	}
	keys := make([]string, 0, len(plans))
	for k := range plans {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []*shared.Rule
	seen := map[shared.RuleID]bool{}
	for _, k := range keys {
		rules, err := BuildOffloadRules(plans[k])
		if err != nil {
			return nil, fmt.Errorf("plan %s: %w", k, err)
		}
		for _, r := range rules {
			if seen[r.ID] {
				return nil, fmt.Errorf("duplicate generated rule id %q", r.ID)
			}
			seen[r.ID] = true
			out = append(out, r)
		}
	}
	return out, nil
}
