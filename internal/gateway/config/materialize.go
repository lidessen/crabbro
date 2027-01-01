package config

import (
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
)

type rawPlan struct {
	Version           int                         `yaml:"version"`
	ID                string                      `yaml:"id"`
	Enabled           *bool                       `yaml:"enabled,omitempty"`
	Direct            *DirectSpec                 `yaml:"direct,omitempty"`
	Description       string                      `yaml:"description,omitempty"`
	Billing           *api.PlanBilling            `yaml:"billing,omitempty"`
	Provider          string                      `yaml:"provider,omitempty"`
	Credential        string                      `yaml:"credential,omitempty"`
	QuotaCredential   string                      `yaml:"quotaCredential,omitempty"`
	SIWC              *SIWCSpec                   `yaml:"siwc,omitempty"`
	ProxyURL          string                      `yaml:"proxyUrl,omitempty"`
	Timeout           TimeoutSpec                 `yaml:"timeout,omitempty"`
	Cache             CacheSpec                   `yaml:"cache,omitempty"`
	Limits            LimitsSpec                  `yaml:"limits,omitempty"`
	AutoReset         AutoResetSpec               `yaml:"autoReset,omitempty"`
	QuotaReminder     QuotaReminderSpec           `yaml:"quotaReminder,omitempty"`
	RequestTransform  transform.Spec              `yaml:"requestTransform,omitempty"`
	ResponseTransform transform.ResponseSpec      `yaml:"responseTransform,omitempty"`
	Offload           []PlanOffloadSpec           `yaml:"offload,omitempty"`
	Endpoints         map[string]*rawEndpointSpec `yaml:"endpoints,omitempty"`
	Models            rawModelsField              `yaml:"models"`
	ModelOverrides    map[string]*rawModelSpec    `yaml:"modelOverrides,omitempty"`
}

type rawModelsField struct {
	IsList bool
	List   []string
	Map    map[string]*rawModelSpec
}

func (m *rawModelsField) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.SequenceNode:
		m.IsList = true
		return value.Decode(&m.List)
	case yaml.MappingNode:
		m.IsList = false
		return value.Decode(&m.Map)
	default:
		return fmt.Errorf("models must be a list or mapping")
	}
}

type rawEndpointSpec struct {
	ResponseTransform *rawResponseTransformSpec `yaml:"responseTransform,omitempty"`
	RequestTransform  *rawRequestTransformSpec  `yaml:"requestTransform,omitempty"`
	BaseURL           string                    `yaml:"baseUrl,omitempty"`
	AuthHeader        string                    `yaml:"authHeader,omitempty"`
	AuthPrefix        *string                   `yaml:"authPrefix,omitempty"`
	Headers           map[string]*string        `yaml:"headers,omitempty"`
	APIVersion        string                    `yaml:"apiVersion,omitempty"`
}

type rawModelSpec struct {
	ResponseTransform *rawResponseTransformSpec `yaml:"responseTransform,omitempty"`
	RequestTransform  *rawRequestTransformSpec  `yaml:"requestTransform,omitempty"`
	Endpoints         *[]string                 `yaml:"endpoints,omitempty"`
	ModelFamily       string                    `yaml:"modelFamily,omitempty"`
	Tier              string                    `yaml:"tier,omitempty"`
	CodingScore       *float64                  `yaml:"codingScore,omitempty"`
	ContextWindow     int                       `yaml:"contextWindow,omitempty"`
	MaxOutputTokens   int                       `yaml:"maxOutputTokens,omitempty"`
	CacheTTL          string                    `yaml:"cacheTtl,omitempty"`
	Pricing           *TokenPricing             `yaml:"pricing,omitempty"`
	Capabilities      rawCapabilitiesPatch      `yaml:"capabilities,omitempty"`
	ExtraBody         map[string]any            `yaml:"extraBody,omitempty"`
}

type rawCapabilitiesPatch struct {
	Tools            *bool `yaml:"tools,omitempty"`
	CountTokens      *bool `yaml:"countTokens,omitempty"`
	WebSearch        *bool `yaml:"webSearch,omitempty"`
	Vision           *bool `yaml:"vision,omitempty"`
	Thinking         *bool `yaml:"thinking,omitempty"`
	StructuredOutput *bool `yaml:"structuredOutput,omitempty"`
	PromptCache      *bool `yaml:"promptCache,omitempty"`
}

type rawRequestTransformSpec struct {
	StripHeaders     *[]string                    `yaml:"stripHeaders,omitempty"`
	SetHeaders       map[string]string            `yaml:"setHeaders,omitempty"`
	Path             *string                      `yaml:"path,omitempty"`
	PathPrefix       *string                      `yaml:"pathPrefix,omitempty"`
	Query            map[string]*string           `yaml:"query,omitempty"`
	DropBodyFields   *[]string                    `yaml:"dropBodyFields,omitempty"`
	RenameBodyFields map[string]string            `yaml:"renameBodyFields,omitempty"`
	BodyRewrites     *[]transform.JSONRewriteSpec `yaml:"bodyRewrites,omitempty"`
	SetBodyFields    map[string]any               `yaml:"setBodyFields,omitempty"`
}

type rawResponseTransformSpec struct {
	StripHeaders     *[]string         `yaml:"stripHeaders,omitempty"`
	SetHeaders       map[string]string `yaml:"setHeaders,omitempty"`
	UnwrapPath       string            `yaml:"unwrapPath,omitempty"`
	ExtractField     string            `yaml:"extractField,omitempty"`
	DropBodyFields   *[]string         `yaml:"dropBodyFields,omitempty"`
	RenameBodyFields map[string]string `yaml:"renameBodyFields,omitempty"`
	SetBodyFields    map[string]any    `yaml:"setBodyFields,omitempty"`
}

func materializePlan(raw *rawPlan, reg *provider.Registry, catalog *ModelCatalog, filename string) (*Plan, bool, []shared.Diagnostic) {
	var diags []shared.Diagnostic

	plan := &Plan{
		Version:           raw.Version,
		ID:                raw.ID,
		Enabled:           raw.Enabled,
		Direct:            raw.Direct,
		Description:       raw.Description,
		Provider:          raw.Provider,
		Credential:        raw.Credential,
		QuotaCredential:   raw.QuotaCredential,
		SIWC:              raw.SIWC,
		ProxyURL:          raw.ProxyURL,
		Timeout:           raw.Timeout,
		Cache:             raw.Cache,
		Limits:            raw.Limits,
		AutoReset:         raw.AutoReset,
		QuotaReminder:     raw.QuotaReminder,
		RequestTransform:  raw.RequestTransform,
		ResponseTransform: raw.ResponseTransform,
		Offload:           raw.Offload,
		Endpoints:         map[string]*EndpointSpec{},
		Models:            map[string]*ModelSpec{},
	}

	var spec provider.ProviderSpec
	hasProvider := false
	providerMissing := false
	if raw.Provider != "" {
		if reg == nil {
			reg = provider.DefaultRegistry
		}
		mod, ok := reg.LookupModule(raw.Provider)
		if !ok {
			providerMissing = true
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.provider",
				Message: fmt.Sprintf("unknown provider %q", raw.Provider),
			})
		} else {
			spec = mod.Spec()
			hasProvider = true
		}
	}

	if hasProvider {
		plan.Billing = mergeBilling(spec.Billing, raw.Billing)
	} else {
		plan.Billing = mergeBilling(nil, raw.Billing)
	}

	endpointsResolved := true
	if raw.Endpoints == nil {
		switch {
		case raw.Provider == "":
			endpointsResolved = false
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.endpoints",
				Message: "endpoints are required when provider is omitted",
			})
		case providerMissing:
			endpointsResolved = false
		case len(spec.Endpoints) == 0:
			endpointsResolved = false
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.endpoints",
				Message: fmt.Sprintf("provider %q has no default endpoints", raw.Provider),
			})
		default:
			if raw.SIWC != nil {
				if epDef, ok := spec.Endpoints[ProtocolOpenAIResponses]; ok {
					plan.Endpoints[ProtocolOpenAIResponses] = materializeEndpoint(epDef, nil)
				} else {
					for proto, epDef := range spec.Endpoints {
						plan.Endpoints[proto] = materializeEndpoint(epDef, nil)
					}
				}
			} else {
				for proto, epDef := range spec.Endpoints {
					plan.Endpoints[proto] = materializeEndpoint(epDef, nil)
				}
			}
		}
	} else {
		for _, proto := range sortedKeys(raw.Endpoints) {
			rawEp := raw.Endpoints[proto]
			if rawEp == nil {
				diags = append(diags, shared.Diagnostic{
					File:    filename,
					Path:    "$.endpoints." + proto,
					Message: "endpoint is empty",
				})
				continue
			}
			var defEp provider.EndpointDefault
			if hasProvider {
				defEp = spec.Endpoints[proto]
			}
			plan.Endpoints[proto] = materializeEndpoint(defEp, rawEp)
		}
	}

	type modelEntry struct {
		id   string
		spec *rawModelSpec
	}
	var orderedModels []modelEntry

	if raw.Models.IsList {
		activated := make(map[string]bool, len(raw.Models.List))
		dupReported := false
		for _, id := range raw.Models.List {
			if strings.TrimSpace(id) == "" {
				diags = append(diags, shared.Diagnostic{
					File:    filename,
					Path:    "$.models",
					Message: "model id cannot be empty",
				})
				continue
			}
			if activated[id] {
				if !dupReported {
					dupReported = true
					diags = append(diags, shared.Diagnostic{
						File:    filename,
						Path:    "$.models",
						Message: fmt.Sprintf("duplicate model %q in models list", id),
					})
				}
				continue
			}
			activated[id] = true
			orderedModels = append(orderedModels, modelEntry{id: id, spec: raw.ModelOverrides[id]})
		}
		if raw.ModelOverrides != nil {
			for _, id := range sortedKeys(raw.ModelOverrides) {
				if !activated[id] {
					diags = append(diags, shared.Diagnostic{
						File:    filename,
						Path:    "$.modelOverrides." + id,
						Message: fmt.Sprintf("model %q in modelOverrides is not listed in models", id),
					})
				}
			}
		}
	} else {
		if raw.ModelOverrides != nil {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.modelOverrides",
				Message: "modelOverrides is only allowed when models is a list",
			})
		}
		for _, id := range sortedKeys(raw.Models.Map) {
			if strings.TrimSpace(id) == "" {
				diags = append(diags, shared.Diagnostic{
					File:    filename,
					Path:    "$.models",
					Message: "model id cannot be empty",
				})
				continue
			}
			orderedModels = append(orderedModels, modelEntry{id: id, spec: raw.Models.Map[id]})
		}
	}

	for _, entry := range orderedModels {
		var defMs provider.ModelDefault
		var hasCatalogModel bool
		if hasProvider {
			defMs, hasCatalogModel = spec.Models[entry.id]
		}
		catDefaultFamily, catDefaultExact, catProvider := catalog.lookup(raw.Provider, entry.id)
		plan.Models[entry.id] = materializeModel(
			entry.id,
			defMs,
			hasCatalogModel,
			catDefaultFamily,
			catDefaultExact,
			catProvider,
			entry.spec,
			plan.Endpoints,
			endpointsResolved,
			filename,
			&diags,
		)
	}

	return plan, endpointsResolved, diags
}

func materializeEndpoint(def provider.EndpointDefault, user *rawEndpointSpec) *EndpointSpec {
	ep := &EndpointSpec{
		BaseURL:           def.BaseURL,
		AuthHeader:        def.AuthHeader,
		AuthPrefix:        def.AuthPrefix,
		APIVersion:        def.APIVersion,
		Headers:           mergeEndpointHeaders(def.Headers, nil),
		RequestTransform:  mergeRequestTransform(def.RequestTransform, nil),
		ResponseTransform: mergeResponseTransform(def.ResponseTransform, nil),
	}
	if user == nil {
		return ep
	}
	if user.BaseURL != "" {
		ep.BaseURL = user.BaseURL
	}
	if user.AuthHeader != "" {
		ep.AuthHeader = user.AuthHeader
	}
	if user.AuthPrefix != nil {
		ep.AuthPrefix = *user.AuthPrefix
	}
	if user.APIVersion != "" {
		ep.APIVersion = user.APIVersion
	}
	ep.Headers = mergeEndpointHeaders(def.Headers, user.Headers)
	ep.RequestTransform = mergeRequestTransform(def.RequestTransform, user.RequestTransform)
	ep.ResponseTransform = mergeResponseTransform(def.ResponseTransform, user.ResponseTransform)
	return ep
}

func materializeModel(
	modelID string,
	def provider.ModelDefault,
	hasCatalogModel bool,
	catDefaultFamily *rawModelSpec,
	catDefaultExact *rawModelSpec,
	catProvider *rawModelSpec,
	user *rawModelSpec,
	planEndpoints map[string]*EndpointSpec,
	endpointsResolved bool,
	filename string,
	diags *[]shared.Diagnostic,
) *ModelSpec {
	base := provider.DefaultModelDefaults()
	ms := &ModelSpec{
		Tier:            base.Tier,
		CodingScore:     cloneFloat64Ptr(base.CodingScore),
		ContextWindow:   base.ContextWindow,
		MaxOutputTokens: base.MaxOutputTokens,
		CacheTTL:        base.CacheTTL,
	}
	capPatch := cloneCapabilitiesPatch(base.Capabilities)
	var endpointsOverride *[]string
	contextWindowExplicit := false

	if hasCatalogModel {
		if def.ModelFamily != "" {
			ms.ModelFamily = def.ModelFamily
		}
		if def.Tier != "" {
			ms.Tier = def.Tier
		}
		if def.CodingScore != nil {
			ms.CodingScore = cloneFloat64Ptr(def.CodingScore)
		}
		if def.ContextWindow > 0 {
			ms.ContextWindow = def.ContextWindow
			contextWindowExplicit = true
		}
		if def.MaxOutputTokens > 0 {
			ms.MaxOutputTokens = def.MaxOutputTokens
		}
		if def.CacheTTL != "" {
			ms.CacheTTL = def.CacheTTL
		}
		applyProviderCapabilitiesPatch(&capPatch, def.Capabilities)
		ms.ExtraBody = mergeExtraBody(ms.ExtraBody, def.ExtraBody)
		ms.RequestTransform = mergeRequestTransform(def.RequestTransform, nil)
		ms.ResponseTransform = mergeResponseTransform(def.ResponseTransform, nil)
		if len(def.Endpoints) > 0 {
			cp := append([]string(nil), def.Endpoints...)
			endpointsOverride = &cp
		}
	}

	if applyRawModelOverride(ms, &capPatch, &endpointsOverride, catDefaultFamily) {
		contextWindowExplicit = true
	}
	if applyRawModelOverride(ms, &capPatch, &endpointsOverride, catDefaultExact) {
		contextWindowExplicit = true
	}
	if applyRawModelOverride(ms, &capPatch, &endpointsOverride, catProvider) {
		contextWindowExplicit = true
	}
	if applyRawModelOverride(ms, &capPatch, nil, user) {
		contextWindowExplicit = true
	}
	if !contextWindowExplicit {
		ms.contextWindowFallback = true
	}

	ms.Capabilities = materializeCapabilities(capPatch)

	if user != nil && user.Endpoints != nil {
		if len(*user.Endpoints) > 0 {
			ms.Endpoints = append([]string(nil), (*user.Endpoints)...)
		}
		// Explicit empty [] leaves ms.Endpoints nil ("all Plan.Endpoints").
	} else if endpointsOverride != nil && len(*endpointsOverride) > 0 && endpointsResolved {
		var intersection []string
		for _, proto := range *endpointsOverride {
			if planEndpoints[proto] != nil {
				intersection = append(intersection, proto)
			}
		}
		if len(intersection) == 0 {
			*diags = append(*diags, shared.Diagnostic{
				File:    filename,
				Path:    "$.models." + modelID + ".endpoints",
				Message: fmt.Sprintf("model %q catalog endpoints have no overlap with plan endpoints", modelID),
			})
		} else {
			ms.Endpoints = intersection
		}
	}

	return ms
}

func applyRawModelOverride(
	ms *ModelSpec,
	capPatch *provider.CapabilitiesPatch,
	endpointsOverride **[]string,
	override *rawModelSpec,
) bool {
	if override == nil {
		return false
	}
	contextWindowSet := false
	if override.ModelFamily != "" {
		ms.ModelFamily = override.ModelFamily
	}
	if override.Tier != "" {
		ms.Tier = override.Tier
	}
	if override.CodingScore != nil {
		ms.CodingScore = cloneFloat64Ptr(override.CodingScore)
	}
	if override.ContextWindow > 0 {
		ms.ContextWindow = override.ContextWindow
		contextWindowSet = true
	}
	if override.MaxOutputTokens > 0 {
		ms.MaxOutputTokens = override.MaxOutputTokens
	}
	if override.CacheTTL != "" {
		ms.CacheTTL = override.CacheTTL
	}
	if override.Pricing != nil {
		ms.Pricing = override.Pricing.Clone()
	}
	applyCapabilitiesPatch(capPatch, override.Capabilities)
	ms.ExtraBody = mergeExtraBody(ms.ExtraBody, override.ExtraBody)
	ms.RequestTransform = mergeRequestTransform(ms.RequestTransform, override.RequestTransform)
	ms.ResponseTransform = mergeResponseTransform(ms.ResponseTransform, override.ResponseTransform)
	if endpointsOverride != nil && override.Endpoints != nil {
		cp := append([]string(nil), (*override.Endpoints)...)
		*endpointsOverride = &cp
	}
	return contextWindowSet
}

func defaultTransformSpec() transform.Spec                 { return transform.Spec{} }
func defaultResponseTransformSpec() transform.ResponseSpec { return transform.ResponseSpec{} }

func applyProviderCapabilitiesPatch(dst *provider.CapabilitiesPatch, src provider.CapabilitiesPatch) {
	if src.Tools != nil {
		dst.Tools = cloneBoolPtr(src.Tools)
	}
	if src.CountTokens != nil {
		dst.CountTokens = cloneBoolPtr(src.CountTokens)
	}
	if src.WebSearch != nil {
		dst.WebSearch = cloneBoolPtr(src.WebSearch)
	}
	if src.Vision != nil {
		dst.Vision = cloneBoolPtr(src.Vision)
	}
	if src.Thinking != nil {
		dst.Thinking = cloneBoolPtr(src.Thinking)
	}
	if src.StructuredOutput != nil {
		dst.StructuredOutput = cloneBoolPtr(src.StructuredOutput)
	}
	if src.PromptCache != nil {
		dst.PromptCache = cloneBoolPtr(src.PromptCache)
	}
}

func cloneCapabilitiesPatch(c provider.CapabilitiesPatch) provider.CapabilitiesPatch {
	return provider.CapabilitiesPatch{
		Tools:            cloneBoolPtr(c.Tools),
		CountTokens:      cloneBoolPtr(c.CountTokens),
		WebSearch:        cloneBoolPtr(c.WebSearch),
		Vision:           cloneBoolPtr(c.Vision),
		Thinking:         cloneBoolPtr(c.Thinking),
		StructuredOutput: cloneBoolPtr(c.StructuredOutput),
		PromptCache:      cloneBoolPtr(c.PromptCache),
	}
}

func applyCapabilitiesPatch(dst *provider.CapabilitiesPatch, src rawCapabilitiesPatch) {
	if src.Tools != nil {
		dst.Tools = cloneBoolPtr(src.Tools)
	}
	if src.CountTokens != nil {
		dst.CountTokens = cloneBoolPtr(src.CountTokens)
	}
	if src.WebSearch != nil {
		dst.WebSearch = cloneBoolPtr(src.WebSearch)
	}
	if src.Vision != nil {
		dst.Vision = cloneBoolPtr(src.Vision)
	}
	if src.Thinking != nil {
		dst.Thinking = cloneBoolPtr(src.Thinking)
	}
	if src.StructuredOutput != nil {
		dst.StructuredOutput = cloneBoolPtr(src.StructuredOutput)
	}
	if src.PromptCache != nil {
		dst.PromptCache = cloneBoolPtr(src.PromptCache)
	}
}

func materializeCapabilities(p provider.CapabilitiesPatch) Capabilities {
	var c Capabilities
	if p.Tools != nil {
		c.Tools = *p.Tools
	}
	if p.WebSearch != nil {
		c.WebSearch = *p.WebSearch
	}
	if p.Vision != nil {
		c.Vision = *p.Vision
	}
	if p.Thinking != nil {
		c.Thinking = *p.Thinking
	}
	if p.StructuredOutput != nil {
		c.StructuredOutput = *p.StructuredOutput
	}
	c.CountTokens = cloneBoolPtr(p.CountTokens)
	c.PromptCache = cloneBoolPtr(p.PromptCache)
	return c
}

func mergeEndpointHeaders(def map[string]string, user map[string]*string) map[string]string {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]string, len(def)+len(user))
	for k, v := range def {
		out[k] = v
	}
	for k, v := range user {
		for existing := range out {
			if strings.EqualFold(existing, k) {
				delete(out, existing)
			}
		}
		if v != nil {
			out[k] = *v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeStringHeaders(def, user map[string]string) map[string]string {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]string, len(def)+len(user))
	for k, v := range def {
		out[k] = v
	}
	for k, v := range user {
		for existing := range out {
			if strings.EqualFold(existing, k) {
				delete(out, existing)
			}
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeStringMap(def, user map[string]string) map[string]string {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]string, len(def)+len(user))
	for k, v := range def {
		out[k] = v
	}
	for k, v := range user {
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeQuery(def, user map[string]*string) map[string]*string {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]*string, len(def)+len(user))
	for k, v := range def {
		out[k] = cloneStringPtr(v)
	}
	for k, v := range user {
		// Null overrides any inherited value and stays nil so transform.Apply
		// strips incoming client query parameters for this key.
		out[k] = cloneStringPtr(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeExtraBody(def, user map[string]any) map[string]any {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]any, len(def)+len(user))
	for k, v := range def {
		if v == nil {
			continue
		}
		out[k] = cloneAnyValue(v)
	}
	for k, v := range user {
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = cloneAnyValue(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeAnyMap(def, user map[string]any) map[string]any {
	if len(def) == 0 && len(user) == 0 {
		return nil
	}
	out := make(map[string]any, len(def)+len(user))
	for k, v := range def {
		out[k] = cloneAnyValue(v)
	}
	for k, v := range user {
		out[k] = cloneAnyValue(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeRequestTransform(def transform.Spec, user *rawRequestTransformSpec) transform.Spec {
	out := cloneTransformSpec(def)
	if user == nil {
		return out
	}
	if user.StripHeaders != nil {
		out.StripHeaders = cloneStringSlice(*user.StripHeaders)
	}
	if len(user.SetHeaders) > 0 {
		out.SetHeaders = mergeStringHeaders(out.SetHeaders, user.SetHeaders)
	}
	if user.Path != nil {
		out.Path = cloneStringPtr(user.Path)
	}
	if user.PathPrefix != nil {
		out.PathPrefix = cloneStringPtr(user.PathPrefix)
	}
	if len(user.Query) > 0 {
		out.Query = mergeQuery(out.Query, user.Query)
	}
	if user.DropBodyFields != nil {
		out.DropBodyFields = cloneStringSlice(*user.DropBodyFields)
	}
	if len(user.RenameBodyFields) > 0 {
		out.RenameBodyFields = mergeStringMap(out.RenameBodyFields, user.RenameBodyFields)
	}
	if user.BodyRewrites != nil {
		out.BodyRewrites = cloneJSONRewrites(*user.BodyRewrites)
	}
	if len(user.SetBodyFields) > 0 {
		out.SetBodyFields = mergeAnyMap(out.SetBodyFields, user.SetBodyFields)
	}
	return out
}

func mergeResponseTransform(def transform.ResponseSpec, user *rawResponseTransformSpec) transform.ResponseSpec {
	out := cloneResponseSpec(def)
	if user == nil {
		return out
	}
	if user.StripHeaders != nil {
		out.StripHeaders = cloneStringSlice(*user.StripHeaders)
	}
	if len(user.SetHeaders) > 0 {
		out.SetHeaders = mergeStringHeaders(out.SetHeaders, user.SetHeaders)
	}
	if user.UnwrapPath != "" || user.ExtractField != "" {
		out.UnwrapPath = user.UnwrapPath
		out.ExtractField = user.ExtractField
	}
	if user.DropBodyFields != nil {
		out.DropBodyFields = cloneStringSlice(*user.DropBodyFields)
	}
	if len(user.RenameBodyFields) > 0 {
		out.RenameBodyFields = mergeStringMap(out.RenameBodyFields, user.RenameBodyFields)
	}
	if len(user.SetBodyFields) > 0 {
		out.SetBodyFields = mergeAnyMap(out.SetBodyFields, user.SetBodyFields)
	}
	return out
}

func cloneTransformSpec(s transform.Spec) transform.Spec {
	s.StripHeaders = cloneStringSlice(s.StripHeaders)
	s.SetHeaders = mergeStringMap(s.SetHeaders, nil)
	s.Path = cloneStringPtr(s.Path)
	s.PathPrefix = cloneStringPtr(s.PathPrefix)
	s.Query = mergeQuery(s.Query, nil)
	s.DropBodyFields = cloneStringSlice(s.DropBodyFields)
	s.RenameBodyFields = mergeStringMap(s.RenameBodyFields, nil)
	s.BodyRewrites = cloneJSONRewrites(s.BodyRewrites)
	s.SetBodyFields = mergeAnyMap(s.SetBodyFields, nil)
	return s
}

func cloneResponseSpec(s transform.ResponseSpec) transform.ResponseSpec {
	s.StripHeaders = cloneStringSlice(s.StripHeaders)
	s.SetHeaders = mergeStringMap(s.SetHeaders, nil)
	s.DropBodyFields = cloneStringSlice(s.DropBodyFields)
	s.RenameBodyFields = mergeStringMap(s.RenameBodyFields, nil)
	s.SetBodyFields = mergeAnyMap(s.SetBodyFields, nil)
	return s
}

func cloneJSONRewrites(in []transform.JSONRewriteSpec) []transform.JSONRewriteSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]transform.JSONRewriteSpec, len(in))
	for i, rw := range in {
		rw.Where = mergeAnyMap(rw.Where, nil)
		rw.Set = mergeAnyMap(rw.Set, nil)
		rw.Remove = cloneStringSlice(rw.Remove)
		out[i] = rw
	}
	return out
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneFloat64Ptr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x == nil {
			return nil
		}
		out := make(map[string]any, len(x))
		for k, elem := range x {
			out[k] = cloneAnyValue(elem)
		}
		return out
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = cloneAnyValue(elem)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func mergeBilling(def, user *api.PlanBilling) *api.PlanBilling {
	d := def.Normalized()
	u := user.Normalized()
	if d == nil && u == nil {
		return nil
	}
	var out api.PlanBilling
	if d != nil {
		out = *d
	}
	if u != nil {
		if u.Kind != "" {
			out.Kind = u.Kind
		}
		if u.Cycle != "" {
			out.Cycle = u.Cycle
		}
		if u.Allowance != "" {
			out.Allowance = u.Allowance
		}
		if u.ExpiresAt != "" {
			out.ExpiresAt = u.ExpiresAt
		}
	}
	return out.Normalized()
}

func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
