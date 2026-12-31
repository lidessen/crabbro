package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

//go:embed gateway-plan.v1.json
var planSchemaJSON []byte

//go:embed gateway-route.v1.json
var routeSchemaJSON []byte

//go:embed gateway-policies.v1.json
var policySchemaJSON []byte

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	schemaOnce   sync.Once
	planSchema   *jsonschema.Schema
	routeSchema  *jsonschema.Schema
	policySchema *jsonschema.Schema
	schemaErr    error
)

func loadSchemas() (*jsonschema.Schema, *jsonschema.Schema, *jsonschema.Schema, error) {
	schemaOnce.Do(func() {
		var pDoc, rDoc, polDoc any
		if err := json.Unmarshal(planSchemaJSON, &pDoc); err != nil {
			schemaErr = err
			return
		}
		if err := json.Unmarshal(routeSchemaJSON, &rDoc); err != nil {
			schemaErr = err
			return
		}
		if err := json.Unmarshal(policySchemaJSON, &polDoc); err != nil {
			schemaErr = err
			return
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("https://crabbro.dev/schemas/gateway-plan.v1.json", pDoc); err != nil {
			schemaErr = err
			return
		}
		if err := c.AddResource("https://crabbro.dev/schemas/gateway-route.v1.json", rDoc); err != nil {
			schemaErr = err
			return
		}
		if err := c.AddResource("https://crabbro.dev/schemas/gateway-policies.v1.json", polDoc); err != nil {
			schemaErr = err
			return
		}
		planSchema, schemaErr = c.Compile("https://crabbro.dev/schemas/gateway-plan.v1.json")
		if schemaErr != nil {
			return
		}
		routeSchema, schemaErr = c.Compile("https://crabbro.dev/schemas/gateway-route.v1.json")
		if schemaErr != nil {
			return
		}
		policySchema, schemaErr = c.Compile("https://crabbro.dev/schemas/gateway-policies.v1.json")
	})
	return planSchema, routeSchema, policySchema, schemaErr
}

// ValidatePlanBytes parses, validates, and materializes one plan YAML document
// against provider.DefaultRegistry.
func ValidatePlanBytes(filename, expectedID string, data []byte) (*Plan, []shared.Diagnostic) {
	return ValidatePlanBytesWithCatalog(filename, expectedID, data, provider.DefaultRegistry, nil)
}

// ValidatePlanBytesWithRegistry parses, schema-validates, materializes, and
// validates one plan YAML document against reg (defaulting to provider.DefaultRegistry when nil).
func ValidatePlanBytesWithRegistry(filename, expectedID string, data []byte, reg *provider.Registry) (*Plan, []shared.Diagnostic) {
	return ValidatePlanBytesWithCatalog(filename, expectedID, data, reg, nil)
}

// ValidatePlanBytesWithCatalog parses, schema-validates, materializes, and
// validates one plan YAML document against reg and an optional models.yaml catalog.
func ValidatePlanBytesWithCatalog(filename, expectedID string, data []byte, reg *provider.Registry, catalog *ModelCatalog) (*Plan, []shared.Diagnostic) {
	if int64(len(data)) > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "file exceeds 256 KiB"}}
	}
	norm, err := yamlToJSONAny(data)
	if err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}
	ps, _, _, err := loadSchemas()
	if err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "schema unavailable"}}
	}
	if err := ps.Validate(norm); err != nil {
		return nil, schemaDiags(filename, err)
	}
	var raw rawPlan
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}
	planPtr, endpointsResolved, diags := materializePlan(&raw, reg, catalog, filename)
	plan := *planPtr
	if expectedID != "" && plan.ID != expectedID {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.id", Message: "id does not match the filename"})
	}
	if plan.SIWC != nil {
		if plan.ProxyURL != "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.proxyUrl", Message: "proxyUrl is not allowed for SIWC plans"})
		}
		if plan.SIWC.SessionRef == plan.SIWC.HostIDRef {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.siwc.hostIdRef", Message: "host ID and session must use distinct references"})
		}
		if endpointsResolved && (len(plan.Endpoints) != 1 || plan.Endpoints[ProtocolOpenAIResponses] == nil || plan.Endpoints[ProtocolOpenAIResponses].BaseURL != "https://api.openai.com/v1") {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints", Message: "SIWC requires only the OpenAI Responses endpoint at https://api.openai.com/v1"})
		}
	}
	if plan.ProxyURL != "" {
		u, err := url.Parse(plan.ProxyURL)
		if err != nil || u.Host == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.proxyUrl", Message: "invalid proxy URL"})
		}
	}
	protectedHeaders := []string{}
	for _, proto := range sortedKeys(plan.Endpoints) {
		ep := plan.Endpoints[proto]
		if ep != nil {
			protectedHeaders = append(protectedHeaders, ep.AuthHeader)
		}
	}
	if len(protectedHeaders) == 0 {
		protectedHeaders = append(protectedHeaders, "")
	}
	if err := plan.RequestTransform.Validate(protectedHeaders...); err != nil {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.requestTransform", Message: err.Error()})
	}
	if err := plan.ResponseTransform.Validate(protectedHeaders...); err != nil {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.responseTransform", Message: err.Error()})
	}
	for _, proto := range sortedKeys(plan.Endpoints) {
		ep := plan.Endpoints[proto]
		if ep == nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints." + proto, Message: "endpoint is empty"})
			continue
		}
		if len(ep.Headers) > 0 {
			if err := (transform.Spec{SetHeaders: ep.Headers}).Validate(ep.AuthHeader); err != nil {
				diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints." + proto + ".headers", Message: err.Error()})
			}
		}
		if err := ep.RequestTransform.Validate(ep.AuthHeader); err != nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints." + proto + ".requestTransform", Message: err.Error()})
		}
		if err := ep.ResponseTransform.Validate(ep.AuthHeader); err != nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints." + proto + ".responseTransform", Message: err.Error()})
		}
		u, err := url.Parse(ep.BaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.endpoints." + proto + ".baseUrl", Message: "invalid endpoint baseUrl"})
		}
	}
	for _, model := range sortedKeys(plan.Models) {
		ms := plan.Models[model]
		if ms == nil {
			continue
		}
		for _, proto := range sortedKeys(plan.Endpoints) {
			ep := plan.Endpoints[proto]
			if ep != nil && (len(ms.Endpoints) == 0 || containsProtocol(ms.Endpoints, proto)) {
				if err := ms.ResponseTransform.Validate(ep.AuthHeader); err != nil {
					diags = append(diags, shared.Diagnostic{File: filename, Path: "$.models." + model + ".responseTransform", Message: err.Error()})
				}
				if err := ms.RequestTransform.Validate(ep.AuthHeader); err != nil {
					diags = append(diags, shared.Diagnostic{File: filename, Path: "$.models." + model + ".requestTransform", Message: err.Error()})
					break
				}
			}
		}
		if ms.Pricing != nil && !validTokenPricing(ms.Pricing) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.models." + model + ".pricing", Message: "pricing rates must be finite and non-negative"})
		}
		if endpointsResolved {
			for i, proto := range ms.Endpoints {
				if plan.Endpoints[proto] == nil {
					diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.models.%s.endpoints[%d]", model, i), Message: fmt.Sprintf("endpoint %q is not configured on plan", proto)})
				}
			}
		}
	}
	if plan.Limits.ReservePct != nil {
		v := *plan.Limits.ReservePct
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 95 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.limits.reservePct", Message: "reservePct must be between 0 and 95"})
		}
	}
	hasModelPricing := false
	for _, ms := range plan.Models {
		if ms != nil && ms.Pricing.HasPositiveRate() {
			hasModelPricing = true
			break
		}
	}
	for i, w := range plan.Limits.Windows {
		d, err := ParseDuration(w.Duration)
		if err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.limits.windows[%d].duration", i), Message: "invalid window duration"})
		}
		if w.Pricing != nil && !validTokenPricing(w.Pricing) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.limits.windows[%d].pricing", i), Message: "pricing rates must be finite and non-negative"})
		}
		if w.MaxUSD < 0 || math.IsNaN(w.MaxUSD) || math.IsInf(w.MaxUSD, 0) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.limits.windows[%d].maxUsd", i), Message: "maxUsd must be a positive finite number"})
		} else if w.MaxUSD > 0 && !w.Pricing.HasPositiveRate() && !hasModelPricing {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.limits.windows[%d].maxUsd", i), Message: "maxUsd requires positive token pricing on the window or at least one model"})
		}
		switch w.ResetSchedule {
		case "", "rolling", "fixed", "hourly", "daily", "weekly", "monthly":
		default:
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.limits.windows[%d].resetSchedule", i), Message: "invalid window reset schedule"})
		}
	}
	for i, scope := range plan.AutoReset.Scopes {
		if !ValidResetScope(scope) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.autoReset.scopes[%d]", i), Message: "reset scope must be non-empty and contain no NUL characters"})
		}
	}
	if plan.AutoReset.ExpiringWithin != "" {
		if d, err := ParseDuration(plan.AutoReset.ExpiringWithin); err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.autoReset.expiringWithin", Message: "invalid reset expiry horizon"})
		}
	}
	if plan.AutoReset.MinInterval != "" {
		if d, err := ParseDuration(plan.AutoReset.MinInterval); err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.autoReset.minInterval", Message: "invalid reset minimum interval"})
		}
	}
	if plan.AutoReset.Safeguard.LeadTime != "" {
		if d, err := ParseDuration(plan.AutoReset.Safeguard.LeadTime); err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.autoReset.safeguard.leadTime", Message: "invalid safeguard lead time"})
		}
	}
	if v := plan.AutoReset.Safeguard.MinUsedPercent; v != 0 && (v < 1 || v > 99) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.autoReset.safeguard.minUsedPercent", Message: "safeguard minUsedPercent must be between 1 and 99"})
	}
	if plan.QuotaReminder.LeadTime != "" {
		if d, err := ParseDuration(plan.QuotaReminder.LeadTime); err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: "$.quotaReminder.leadTime", Message: "invalid quota reminder lead time"})
		}
	}
	if err := plan.Billing.Validate(); err != nil {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.billing", Message: err.Error()})
	}
	validationPlan := plan
	validationEnabled := true
	validationPlan.Enabled = &validationEnabled
	if _, err := BuildOffloadRules(&validationPlan); err != nil {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.offload", Message: err.Error()})
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return &plan, nil
}

// IsWarningDiagnostic reports whether d is a non-fatal warning diagnostic
// (for example, a deprecation notice) that must not block loading or commits.
func IsWarningDiagnostic(d shared.Diagnostic) bool {
	return strings.HasPrefix(d.Message, "warning:")
}

// HasBlockingDiagnostic reports whether diags contains at least one fatal
// (non-warning) diagnostic.
func HasBlockingDiagnostic(diags []shared.Diagnostic) bool {
	for _, d := range diags {
		if !IsWarningDiagnostic(d) {
			return true
		}
	}
	return false
}

// ValidateRouteBytes parses and schema-validates one route YAML document.
// Non-fatal deprecation warnings may be returned alongside a non-nil *Route;
// fatal validation errors return a nil *Route.
func ValidateRouteBytes(filename, expectedID string, data []byte) (*Route, []shared.Diagnostic) {
	if int64(len(data)) > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "file exceeds 256 KiB"}}
	}
	norm, err := yamlToJSONAny(data)
	if err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}
	_, rs, _, err := loadSchemas()
	if err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "schema unavailable"}}
	}
	if err := rs.Validate(norm); err != nil {
		return nil, schemaDiags(filename, err)
	}
	var route Route
	if err := yaml.Unmarshal(data, &route); err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}
	var diags []shared.Diagnostic
	if expectedID != "" && route.ID != expectedID {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.id", Message: "id does not match the filename"})
	}
	fam := route.EffectiveFamily()
	for i, operation := range route.Match.Operations {
		proto := protocol.IngressProtocolForOperation(operation)
		if ProtocolFamily(proto) != fam || (len(route.Match.Protocols) > 0 && !containsProtocol(route.Match.Protocols, proto)) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("$.match.operations[%d]", i), Message: "operation is incompatible with the route's protocol or family"})
		}
	}
	if (route.Policy.Advisor != nil || route.Policy.AdvisorRoute != "") && (fam != FamilyGenerative ||
		(len(route.Match.Protocols) > 0 && !containsProtocol(route.Match.Protocols, ProtocolAnthropic))) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.policy.advisor", Message: "advisor requires an Anthropic generative ingress"})
	}
	if route.Policy.Advisor != nil && route.Policy.AdvisorRoute != "" {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.policy.advisor", Message: "advisor and the legacy advisorRoute cannot be used together"})
	}
	for _, proto := range route.Match.Protocols {
		pf := ProtocolFamily(proto)
		if pf != "" && pf != fam {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.match.protocols",
				Message: fmt.Sprintf("protocol %q belongs to family %q, route family is %q", proto, pf, fam),
			})
		}
	}
	for i, tgt := range route.Targets {
		if tgt.MinRemainingPct != nil {
			v := *tgt.MinRemainingPct
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 95 {
				diags = append(diags, shared.Diagnostic{
					File:    filename,
					Path:    fmt.Sprintf("$.targets[%d].minRemainingPct", i),
					Message: "minRemainingPct must be between 0 and 95",
				})
			}
		}
		if tgt.MinContextTokens > 0 && tgt.MaxContextTokens > 0 && tgt.MinContextTokens > tgt.MaxContextTokens {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    fmt.Sprintf("$.targets[%d]", i),
				Message: "minContextTokens exceeds maxContextTokens",
			})
		}
		if fam == FamilyGenerative && ProtocolFamily(tgt.EndpointProtocol) == FamilyDecision {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    fmt.Sprintf("$.targets[%d].endpointProtocol", i),
				Message: "generative route cannot target decision-family endpoint",
			})
		}
		if fam == FamilyDecision && tgt.EndpointProtocol != "" && ProtocolFamily(tgt.EndpointProtocol) != FamilyDecision && !route.Policy.AllowEmulation {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    fmt.Sprintf("$.targets[%d].endpointProtocol", i),
				Message: "decision route targeting generative endpoint requires policy.allowEmulation: true",
			})
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	var warnings []shared.Diagnostic
	if route.Policy.EffectivePreset() == PresetBalanced {
		for i, tgt := range route.Targets {
			if tgt.Priority >= DeprecatedFallbackPriority && !tgt.Fallback {
				warnings = append(warnings, shared.Diagnostic{
					File:    filename,
					Path:    fmt.Sprintf("$.targets[%d].priority", i),
					Message: "warning: deprecated target.priority >= 150 on balanced route; set fallback: true or declare plan.billing as metered (temporarily treated as fallback: true)",
				})
			} else if tgt.Priority != 0 {
				warnings = append(warnings, shared.Diagnostic{
					File:    filename,
					Path:    fmt.Sprintf("$.targets[%d].priority", i),
					Message: "warning: deprecated target.priority on balanced route; priority is ignored on balanced routes (retained for strict-failover and legacy presets)",
				})
			}
			if tgt.Weight != 0 {
				warnings = append(warnings, shared.Diagnostic{
					File:    filename,
					Path:    fmt.Sprintf("$.targets[%d].weight", i),
					Message: "warning: deprecated target.weight on balanced route; weight is ignored on balanced routes",
				})
			}
		}
	}
	return &route, warnings
}

// ValidateCrossFile checks referential integrity and semantic-family compatibility
// between routes and plans.
func ValidateCrossFile(plans map[string]*Plan, routes map[string]*Route) []shared.Diagnostic {
	var diags []shared.Diagnostic
	for _, plan := range plans {
		if plan == nil || plan.DirectFallbackRoute() == "" {
			continue
		}
		fallback, ok := routes[plan.DirectFallbackRoute()]
		if !ok || !fallback.IsEnabled() {
			diags = append(diags, shared.Diagnostic{
				File:    plan.ID + ".yaml",
				Path:    "$.direct.fallbackRoute",
				Message: fmt.Sprintf("fallback route %q must name an enabled route", plan.DirectFallbackRoute()),
			})
		}
	}
	for _, route := range routes {
		if route == nil {
			continue
		}
		file := route.ID + ".yaml"
		fam := route.EffectiveFamily()
		for i, tgt := range route.Targets {
			plan, ok := plans[tgt.Plan]
			if !ok {
				diags = append(diags, shared.Diagnostic{
					File:    file,
					Path:    fmt.Sprintf("$.targets[%d].plan", i),
					Message: fmt.Sprintf("unknown plan %q", tgt.Plan),
				})
				continue
			}
			ms, ok := plan.Models[tgt.Model]
			if !ok || ms == nil {
				diags = append(diags, shared.Diagnostic{
					File:    file,
					Path:    fmt.Sprintf("$.targets[%d].model", i),
					Message: fmt.Sprintf("model %q is not declared on plan %q", tgt.Model, tgt.Plan),
				})
			}
			if tgt.EndpointProtocol != "" {
				if ms != nil && len(ms.Endpoints) > 0 && !containsProtocol(ms.Endpoints, tgt.EndpointProtocol) {
					diags = append(diags, shared.Diagnostic{File: file, Path: fmt.Sprintf("$.targets[%d].endpointProtocol", i), Message: "endpoint protocol not allowed for model"})
				}
				if _, ok := plan.Endpoints[tgt.EndpointProtocol]; !ok {
					diags = append(diags, shared.Diagnostic{
						File:    file,
						Path:    fmt.Sprintf("$.targets[%d].endpointProtocol", i),
						Message: fmt.Sprintf("endpoint %q is not configured on plan %q", tgt.EndpointProtocol, tgt.Plan),
					})
				}
			} else {
				hasCompatible := false
				for epProto := range plan.Endpoints {
					if ms != nil && len(ms.Endpoints) > 0 && !containsProtocol(ms.Endpoints, epProto) {
						continue
					}
					if fam == FamilyGenerative && ProtocolFamily(epProto) == FamilyGenerative {
						hasCompatible = true
						break
					}
					if fam == FamilyDecision && (ProtocolFamily(epProto) == FamilyDecision || route.Policy.AllowEmulation) {
						hasCompatible = true
						break
					}
				}
				if !hasCompatible {
					diags = append(diags, shared.Diagnostic{
						File:    file,
						Path:    fmt.Sprintf("$.targets[%d]", i),
						Message: fmt.Sprintf("plan %q has no endpoint compatible with family %q", tgt.Plan, fam),
					})
				}
			}
		}
		if route.Policy.SemanticTiering.Enabled {
			decName := route.Policy.SemanticTiering.EffectiveDecisionRoute()
			decRoute, ok := routes[decName]
			if !ok || !decRoute.IsEnabled() || decRoute.EffectiveFamily() != FamilyDecision {
				diags = append(diags, shared.Diagnostic{
					File:    file,
					Path:    "$.policy.semanticTiering.decisionRoute",
					Message: fmt.Sprintf("decisionRoute %q must name an enabled decision-family route", decName),
				})
			}
		}
		advisorRoutes := map[string]string{}
		if name := route.Policy.AdvisorRoute; name != "" {
			advisorRoutes["$.policy.advisorRoute"] = name
		}
		if advisor := route.Policy.Advisor; advisor != nil && advisor.Enabled {
			for model, name := range advisor.Models {
				advisorRoutes["$.policy.advisor.models."+model] = name
			}
		}
		for path, name := range advisorRoutes {
			advisor := routes[name]
			if advisor == nil || !advisor.IsEnabled() || advisor.ID == route.ID ||
				advisor.EffectiveFamily() != FamilyGenerative || advisor.Policy.AdvisorRoute != "" ||
				(advisor.Policy.Advisor != nil && advisor.Policy.Advisor.Enabled) ||
				(len(advisor.Match.Protocols) > 0 && !containsProtocol(advisor.Match.Protocols, ProtocolAnthropic)) {
				diags = append(diags, shared.Diagnostic{
					File: file, Path: path,
					Message: "advisor must target a separate enabled Anthropic generative route without local advice enabled",
				})
			}
		}
	}
	offloadRuleOwner := map[shared.RuleID]string{}
	planIDs := make([]string, 0, len(plans))
	for id := range plans {
		planIDs = append(planIDs, id)
	}
	sort.Strings(planIDs)
	for _, id := range planIDs {
		plan := plans[id]
		if plan == nil || !plan.IsEnabled() || len(plan.Offload) == 0 {
			continue
		}
		rules, err := BuildOffloadRules(plan)
		if err != nil {
			continue
		}
		for _, r := range rules {
			if owner, exists := offloadRuleOwner[r.ID]; exists {
				diags = append(diags, shared.Diagnostic{
					File:    plan.ID + ".yaml",
					Path:    "$.offload",
					Message: fmt.Sprintf("generated offload rule id %q conflicts with plan %q", r.ID, owner),
				})
			} else {
				offloadRuleOwner[r.ID] = plan.ID
			}
		}
	}
	return diags
}

func yamlToJSONAny(data []byte) (any, error) {
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var norm any
	if err := json.Unmarshal(b, &norm); err != nil {
		return nil, err
	}
	return norm, nil
}

func schemaDiags(file string, err error) []shared.Diagnostic {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []shared.Diagnostic{{File: file, Path: "$", Message: err.Error()}}
	}
	var out []shared.Diagnostic
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			p := "$"
			if len(e.InstanceLocation) > 0 {
				p = "$." + strings.Join(e.InstanceLocation, ".")
			}
			msg := "schema constraint violated"
			if e.ErrorKind != nil {
				msg = fmt.Sprint(e.ErrorKind)
			}
			out = append(out, shared.Diagnostic{File: file, Path: p, Message: msg})
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	if len(out) == 0 {
		out = append(out, shared.Diagnostic{File: file, Path: "$", Message: "schema validation failed"})
	}
	return out
}

func containsProtocol(list []string, value string) bool {
	for _, p := range list {
		if p == value {
			return true
		}
	}
	return false
}

func validTokenPricing(p *TokenPricing) bool {
	if p == nil {
		return true
	}
	for _, v := range []float64{
		p.InputPerMillion,
		p.OutputPerMillion,
		p.CacheReadPerMillion,
		p.CacheWritePerMillion,
		p.ReasoningPerMillion,
	} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return false
		}
	}
	return true
}
