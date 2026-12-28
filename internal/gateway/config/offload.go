package config

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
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

// offloadRuleDocument is the request-only subset of the proxy rule format.
type offloadRuleDocument struct {
	Version     int    `yaml:"version"`
	ID          string `yaml:"id"`
	Enabled     bool   `yaml:"enabled"`
	Description string `yaml:"description"`
	Priority    int    `yaml:"priority"`
	FailureMode string `yaml:"failureMode"`
	On          struct {
		Request PlanOffloadMatch `yaml:"request"`
	} `yaml:"on"`
	Request struct {
		Pipeline []offloadStage `yaml:"pipeline"`
	} `yaml:"request"`
}

type offloadStage struct {
	Uses string         `yaml:"uses"`
	With map[string]any `yaml:"with"`
}

var (
	generatedOffloadIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	offloadModelPattern       = regexp.MustCompile(`^\S(.*\S)?$`)
	offloadUpstreamPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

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
	qualify := func(s string) (string, error) {
		if !strings.Contains(s, "/") {
			if _, ok := plan.Models[s]; ok {
				s = plan.ID + "/" + s
			}
		}
		if planID, model, ok := strings.Cut(s, "/"); ok && planID == plan.ID && model != "" {
			if !plan.DirectEnabled() || !plan.AllowsDirectProfile("") {
				return "", fmt.Errorf("direct target %q requires default direct addressing on plan %q", s, plan.ID)
			}
		}
		return s, nil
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
			qualified, qErr := qualify(spec.Model)
			if qErr != nil {
				return nil, fmt.Errorf("offload[%d]: %w", i, qErr)
			}
			spec.Model = qualified
			with["model"] = spec.Model
		}
		if len(spec.ModelOverrides) > 0 {
			overrides := append([]PlanOffloadModelOverride(nil), spec.ModelOverrides...)
			for j := range overrides {
				qualified, qErr := qualify(overrides[j].Target)
				if qErr != nil {
					return nil, fmt.Errorf("offload[%d]: %w", i, qErr)
				}
				overrides[j].Target = qualified
			}
			spec.ModelOverrides = overrides
			with["modelOverrides"] = overrides
		}
		if len(spec.ClientModels) > 0 {
			with["clientModels"] = spec.ClientModels
		}
		if len(spec.ModelMap) > 0 {
			modelMap := make(map[string]string, len(spec.ModelMap))
			for k, target := range spec.ModelMap {
				qualified, qErr := qualify(target)
				if qErr != nil {
					return nil, fmt.Errorf("offload[%d]: %w", i, qErr)
				}
				modelMap[k] = qualified
			}
			spec.ModelMap = modelMap
			with["modelMap"] = modelMap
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
		if !generatedOffloadIDPattern.MatchString(rid) {
			return nil, fmt.Errorf("offload[%d]: invalid generated rule id", i)
		}
		if utf8.RuneCountInString(name) > 1024 {
			return nil, fmt.Errorf("offload[%d]: description exceeds 1024 characters", i)
		}
		if err := validateOffloadParameters(spec); err != nil {
			return nil, fmt.Errorf("offload[%d]: %w", i, err)
		}

		// The rule schema accepts strings for all four request match fields.
		doc := offloadRuleDocument{Version: 1, ID: rid, Enabled: enabled, Description: name, Priority: priority, FailureMode: failureMode}
		doc.On.Request = match
		doc.Request.Pipeline = []offloadStage{{Uses: "crabbro.gateway-offload", With: with}}
		b, err := yaml.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("offload[%d]: %w", i, err)
		}
		if len(b) > 256*1024 {
			return nil, fmt.Errorf("offload[%d]: rule file exceeds 256 KiB", i)
		}
		var decoded offloadRuleDocument
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&decoded); err != nil {
			return nil, fmt.Errorf("offload[%d]: invalid generated rule YAML", i)
		}
		if !validOffloadTemplates(decoded.Request.Pipeline[0].With) {
			return nil, fmt.Errorf("offload[%d]: invalid gateway-offload expression", i)
		}
		script := string(b)
		out = append(out, &shared.Rule{Source: "gateway-plan", ID: shared.RuleID(rid), Name: name, Priority: priority, Enabled: enabled, Script: script, FailureMode: failureMode})
	}
	return out, nil
}

// validateOffloadParameters mirrors the proxy schema and the static override checks.
func validateOffloadParameters(spec PlanOffloadSpec) error {
	if len(spec.ModelOverrides) == 0 {
		if !offloadModelPattern.MatchString(spec.Model) {
			return fmt.Errorf("gateway-offload requires a valid target model or modelOverrides")
		}
	} else {
		if spec.Model != "" || len(spec.ModelMap) > 0 || len(spec.ClientModels) > 0 || spec.PreserveClientModel != nil {
			return fmt.Errorf("gateway-offload modelOverrides cannot be combined with model, modelMap, clientModels, or preserveClientModel")
		}
		if err := validateOffloadOverrides(spec.ModelOverrides); err != nil {
			return err
		}
	}
	if len(spec.ClientModels) > 64 {
		return fmt.Errorf("gateway-offload clientModels allows at most 64 models")
	}
	clientModels := make(map[string]bool, len(spec.ClientModels))
	for _, model := range spec.ClientModels {
		if !offloadModelPattern.MatchString(model) || utf8.RuneCountInString(model) > 128 || clientModels[model] {
			return fmt.Errorf("gateway-offload clientModels requires unique valid model IDs")
		}
		clientModels[model] = true
	}
	for model, target := range spec.ModelMap {
		if !offloadModelPattern.MatchString(model) || !offloadModelPattern.MatchString(target) {
			return fmt.Errorf("gateway-offload modelMap requires valid model IDs")
		}
	}
	if spec.WebSearchUpstreamModel != "" && (spec.Protocol != "anthropic-messages" || !offloadUpstreamPattern.MatchString(spec.WebSearchUpstreamModel)) {
		return fmt.Errorf("gateway-offload webSearchUpstreamModel requires an Anthropic Messages model ID")
	}
	if len(spec.FallbackToUpstreamOn) == 0 {
		if spec.FallbackUpstreamModel != "" {
			return fmt.Errorf("gateway-offload fallbackUpstreamModel requires fallbackToUpstreamOn")
		}
		return nil
	}
	if spec.Protocol == "responses" || !offloadUpstreamPattern.MatchString(spec.FallbackUpstreamModel) ||
		(spec.FallbackToUpstream != nil && *spec.FallbackToUpstream) {
		return fmt.Errorf("gateway-offload fallbackToUpstreamOn requires Anthropic, a valid fallbackUpstreamModel, and no legacy fallback")
	}
	reasons := make(map[string]bool)
	for _, reason := range spec.FallbackToUpstreamOn {
		switch shared.OffloadFailure(reason) {
		case shared.OffloadGatewayUnavailable, shared.OffloadRoutingUnavailable, shared.OffloadUpstreamUnavailable:
		default:
			return fmt.Errorf("gateway-offload fallbackToUpstreamOn contains an unsupported failure")
		}
		if reasons[reason] {
			return fmt.Errorf("gateway-offload fallbackToUpstreamOn repeats a failure")
		}
		reasons[reason] = true
	}
	return nil
}

func validateOffloadOverrides(overrides []PlanOffloadModelOverride) error {
	if len(overrides) > 64 {
		return fmt.Errorf("gateway-offload modelOverrides allows at most 64 groups")
	}
	models := make(map[string]bool)
	for i, group := range overrides {
		if len(group.Models) == 0 || len(group.Models) > 64 || !validOffloadOverrideModel(group.Target) {
			return fmt.Errorf("gateway-offload modelOverrides group %d requires valid models and a target", i+1)
		}
		for _, model := range group.Models {
			id := protocol.NormalizeModelName(model)
			if !validOffloadOverrideModel(model) || id == "" || models[id] {
				return fmt.Errorf("gateway-offload modelOverrides group %d requires unique valid client model IDs", i+1)
			}
			models[id] = true
		}
	}
	return nil
}

func validOffloadOverrideModel(model string) bool {
	return len(model) <= 128 && strings.TrimSpace(model) == model && offloadModelPattern.MatchString(model)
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

// Offload parameters can contain whole rule expressions. The generated stage
// has no preceding pipeline outputs in scope.
func validOffloadTemplates(value any) bool {
	switch value := value.(type) {
	case string:
		if !strings.Contains(value, "${{") {
			return true
		}
		body, ok := strings.CutPrefix(strings.TrimSpace(value), "${{")
		if !ok || !strings.HasSuffix(body, "}}") || strings.Contains(strings.TrimSuffix(body, "}}"), "${{") {
			return false
		}
		body, _, _ = strings.Cut(body, "}}")
		expr := offloadExpression{rest: strings.TrimSpace(body)}
		return expr.parse() && expr.remaining() == ""
	case map[string]any:
		for _, child := range value {
			if !validOffloadTemplates(child) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !validOffloadTemplates(child) {
				return false
			}
		}
	}
	return true
}

var (
	offloadExprIdent  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*`)
	offloadExprString = regexp.MustCompile(`^"([^"\\]|\\["\\n])*"`)
	offloadExprNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?`)
	offloadExprIndex  = regexp.MustCompile(`^[0-9]+`)
)

type offloadExpression struct {
	rest string
}

func (e *offloadExpression) remaining() string {
	e.rest = strings.TrimLeft(e.rest, " \t\n")
	return e.rest
}

func (e *offloadExpression) take(token string) bool {
	rest, ok := strings.CutPrefix(e.remaining(), token)
	e.rest = rest
	return ok
}

func (e *offloadExpression) token(pattern *regexp.Regexp) string {
	value := pattern.FindString(e.remaining())
	e.rest = e.rest[len(value):]
	return value
}

func (e *offloadExpression) parse() bool {
	for {
		if !e.operand() {
			return false
		}
		if (e.take("==") || e.take("!=")) && !e.operand() {
			return false
		}
		if !e.take("&&") && !e.take("||") {
			return true
		}
	}
}

func (e *offloadExpression) operand() bool {
	for !strings.HasPrefix(e.remaining(), "!=") && e.take("!") {
	}
	if e.take("(") {
		return e.parse() && e.take(")")
	}
	if e.token(offloadExprString) != "" {
		return true
	}
	if number := e.token(offloadExprNumber); number != "" {
		_, err := strconv.ParseFloat(number, 64)
		return err == nil
	}
	name := e.token(offloadExprIdent)
	switch name {
	case "":
		return false
	case "true", "false", "null":
		return true
	}
	for {
		switch {
		case e.take("."):
			if name == "pipeline" || e.token(offloadExprIdent) == "" {
				return false
			}
		case e.take("["):
			if name == "pipeline" || (e.token(offloadExprString) == "" && e.token(offloadExprIndex) == "") || !e.take("]") {
				return false
			}
		default:
			return true
		}
	}
}
