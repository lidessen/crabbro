package opencodeprovider

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
)

type opencodeModule struct {
	manager *Manager
	record  TrustedPackageRecord
	spec    provider.ProviderSpec
}

var (
	_ provider.Module                   = (*opencodeModule)(nil)
	_ provider.TransportProvider        = (*opencodeModule)(nil)
	_ provider.ManagedAuthProvider      = (*opencodeModule)(nil)
	_ provider.ModelEligibilityProvider = (*opencodeModule)(nil)
	_ provider.QuotaProber              = (*opencodeModule)(nil)
)

func newOpencodeModule(m *Manager, rec TrustedPackageRecord) *opencodeModule {
	return &opencodeModule{
		manager: m,
		record:  rec.clone(),
		spec:    specForRecord(rec),
	}
}

func boolPtr(v bool) *bool { return &v }

func hasModality(values []string, want string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

func specForRecord(rec TrustedPackageRecord) provider.ProviderSpec {
	var methods []provider.AuthMethodSpec
	seenAuth := make(map[provider.AuthKind]bool)
	for _, method := range rec.AuthMethods {
		kind := provider.APIKey
		if strings.EqualFold(strings.TrimSpace(method.Type), "oauth") {
			kind = provider.OAuthSIWC
		}
		if seenAuth[kind] {
			continue
		}
		seenAuth[kind] = true
		methods = append(methods, provider.AuthMethodSpec{Kind: kind})
	}
	if len(methods) == 0 {
		methods = []provider.AuthMethodSpec{{Kind: provider.APIKey}}
	}
	models := make(map[string]provider.ModelDefault, len(rec.Models))
	defaultModels := make([]string, 0, len(rec.Models))
	for _, dm := range rec.Models {
		id := strings.TrimSpace(dm.ID)
		if id == "" {
			continue
		}
		contextWindow := dm.ContextWindow
		if contextWindow < 1024 {
			contextWindow = 0
		}
		maxOut := dm.MaxOutputTokens
		if maxOut < 0 {
			maxOut = 0
		}
		caps := provider.CapabilitiesPatch{
			Tools:    boolPtr(dm.ToolCall),
			Thinking: boolPtr(dm.Reasoning),
		}
		if hasModality(dm.Modalities.Input, "image") {
			caps.Vision = boolPtr(true)
		}
		models[id] = provider.ModelDefault{
			Endpoints:       []string{protocol.ProtocolOpenAIChat},
			ContextWindow:   contextWindow,
			MaxOutputTokens: maxOut,
			Capabilities:    caps,
		}
		defaultModels = append(defaultModels, id)
	}
	sort.Strings(defaultModels)
	endpoints := map[string]provider.EndpointDefault{}
	displayName := strings.TrimSpace(rec.DisplayName)
	if displayName == "" {
		displayName = rec.ProviderID
	}
	baseURL := strings.TrimSpace(rec.BaseURL)
	if baseURL != "" {
		endpoints[protocol.ProtocolOpenAIChat] = provider.EndpointDefault{BaseURL: baseURL}
	}
	return provider.ProviderSpec{
		ID:                rec.ProviderID,
		DisplayName:       displayName,
		DefaultBaseURL:    baseURL,
		DefaultEndpoints:  []string{protocol.ProtocolOpenAIChat},
		DefaultModels:     defaultModels,
		PluginAuthMethods: methods,
		Endpoints:         endpoints,
		Models:            models,
	}
}

func (m *opencodeModule) Spec() provider.ProviderSpec {
	return m.spec.Clone()
}

func (m *opencodeModule) Match(target provider.TargetContext) bool {
	return m != nil && strings.EqualFold(strings.TrimSpace(target.ProviderID), m.record.ProviderID)
}

// TransportFor returns a transport that streams requests through the provider
// plugin's loader fetch implementation using target.CredentialRef.
func (m *opencodeModule) TransportFor(target provider.TargetContext) (http.RoundTripper, bool) {
	if m == nil || m.manager == nil {
		return nil, false
	}
	return &opencodeRoundTripper{
		manager: m.manager,
		record:  m.record.clone(),
		target:  target,
	}, true
}

// ManagesAuthHeaders reports that the provider plugin's loader owns upstream
// authentication headers; the gateway must not inject its own credential header.
func (m *opencodeModule) ManagesAuthHeaders() bool { return true }

// ExtractScrubValues returns every secret token contained in rawSecret.
func (m *opencodeModule) ExtractScrubValues(rawSecret string) []string {
	return ScrubValues(rawSecret)
}

// EligibleModels returns the account-scoped eligible model set when the plugin
// declares a provider.models hook, using a TTL cache per (provider, credential).
func (m *opencodeModule) EligibleModels(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
	if m == nil || m.manager == nil {
		return nil, false, nil
	}
	if !m.record.HasModelFilter {
		return nil, false, nil
	}
	credRef := strings.TrimSpace(target.CredentialRef)
	if credRef == "" && strings.TrimSpace(target.PlanID) != "" {
		credRef = SecretRefForPlan(m.record.ProviderID, target.PlanID)
	}
	if credRef == "" {
		return nil, true, errors.New("missing credential reference")
	}
	list, err := m.manager.eligibleModelsFor(ctx, m.record, target.PlanID, credRef, false)
	if err != nil {
		return nil, true, err
	}
	out := make(map[string]bool, len(list))
	for _, id := range list {
		out[id] = true
	}
	return out, true, nil
}

type opencodeRoundTripper struct {
	manager *Manager
	record  TrustedPackageRecord
	target  provider.TargetContext
}

func (rt *opencodeRoundTripper) resolveTargetURL(req *http.Request) (string, error) {
	if req.URL != nil && req.URL.Scheme != "" && req.URL.Host != "" {
		return req.URL.String(), nil
	}
	base := strings.TrimSpace(rt.target.BaseURL)
	if base == "" && len(rt.target.Endpoints) > 0 {
		base = strings.TrimSpace(rt.target.Endpoints[rt.target.Protocol])
	}
	if base == "" {
		base = strings.TrimSpace(rt.record.BaseURL)
	}
	if base == "" {
		return "", errors.New("missing provider target base url")
	}
	bu, err := url.Parse(base)
	if err != nil || (bu.Scheme != "http" && bu.Scheme != "https") || bu.Host == "" {
		return "", errors.New("invalid provider target base url")
	}
	if req.URL != nil {
		if req.URL.Path != "" {
			path := req.URL.Path
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
			bu.Path = strings.TrimRight(bu.Path, "/") + path
		}
		bu.RawQuery = req.URL.RawQuery
	}
	return bu.String(), nil
}

func (rt *opencodeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("nil request")
	}
	if rt == nil || rt.manager == nil || rt.manager.host == nil {
		return nil, errors.New("opencode provider is unavailable")
	}
	targetURL, err := rt.resolveTargetURL(req)
	if err != nil {
		return nil, err
	}
	providerID := strings.TrimSpace(rt.target.ProviderID)
	if providerID == "" {
		providerID = rt.record.ProviderID
	}
	credRef := strings.TrimSpace(rt.target.CredentialRef)
	if credRef == "" && strings.TrimSpace(rt.target.PlanID) != "" {
		credRef = SecretRefForPlan(providerID, rt.target.PlanID)
	}
	if credRef == "" {
		return nil, errors.New("missing credential reference")
	}
	handle, err := rt.manager.accountHandle(rt.record.ID, providerID, rt.target.PlanID, credRef)
	if err != nil {
		return nil, err
	}
	var body []byte
	if req.Body != nil {
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, errors.New("read provider request body")
		}
	}
	method := strings.TrimSpace(req.Method)
	if method == "" {
		method = http.MethodGet
	}
	headers := req.Header.Clone()
	if headers == nil {
		headers = make(http.Header)
	}
	resp, err := rt.manager.host.FetchStream(req.Context(), FetchRequest{
		PackageID:     rt.record.ID,
		EntryPath:     rt.record.EntryPath(),
		ProviderID:    providerID,
		AccountHandle: handle,
		TargetURL:     targetURL,
		Method:        method,
		Headers:       headers,
		Body:          body,
		Options:       rt.record.Options,
	})
	if err != nil {
		return nil, err
	}
	resp.Request = req
	return resp, nil
}

// ProbeQuota calls the provider plugin's auth.usage hook and maps its result
// to the sanitized gateway quota snapshot.
func (m *opencodeModule) ProbeQuota(ctx context.Context, _ *http.Client, target provider.TargetContext, credential string) (api.RemoteQuotaJSON, error) {
	if m == nil || m.manager == nil {
		return api.RemoteQuotaJSON{}, errors.New("unsupported provider")
	}
	if !m.record.HasUsage {
		return api.RemoteQuotaJSON{}, errors.New("usage probe unsupported")
	}
	providerID := strings.TrimSpace(target.ProviderID)
	if providerID == "" {
		providerID = m.record.ProviderID
	}
	credRef := strings.TrimSpace(target.CredentialRef)
	if credRef == "" && strings.TrimSpace(target.PlanID) != "" {
		credRef = SecretRefForPlan(providerID, target.PlanID)
	}
	if credRef == "" {
		return api.RemoteQuotaJSON{}, errors.New("missing credential reference")
	}
	if m.manager.Secrets == nil || !m.manager.Secrets.Has(credRef) {
		return api.RemoteQuotaJSON{}, errors.New("credential not found")
	}
	rawSecret := credential
	if rawSecret == "" {
		if raw, err := m.manager.Secrets.Get(credRef); err == nil {
			rawSecret = raw
		}
	}
	handle, err := m.manager.accountHandle(m.record.ID, providerID, target.PlanID, credRef)
	if err != nil {
		return api.RemoteQuotaJSON{}, m.scrubError(err, credential, credRef)
	}
	usage, err := m.manager.host.Usage(ctx, hostUsageRequest{
		PackageID:     m.record.ID,
		EntryPath:     m.record.EntryPath(),
		Options:       m.record.Options,
		ProviderID:    providerID,
		AccountHandle: handle,
		Asked:         false,
	}, credRef)
	if err != nil {
		return api.RemoteQuotaJSON{}, m.scrubError(err, credential, credRef)
	}
	scrubValues := m.scrubValues(credential, credRef)
	var q api.RemoteQuotaJSON
	if plan := sanitizeQuotaLabel(usage.Plan, scrubValues); plan != "" {
		q.PlanTier = plan
	}
	for _, w := range usage.Windows {
		name := sanitizeQuotaLabel(w.Name, scrubValues)
		if name == "" {
			name = "window"
		}
		win := api.RemoteQuotaWindow{Name: name}
		if w.Used != nil && !math.IsNaN(*w.Used) && !math.IsInf(*w.Used, 0) {
			used := *w.Used
			win.UsagePct = &used
		}
		if resets := strings.TrimSpace(w.ResetsAt); resets != "" {
			if ts, err := time.Parse(time.RFC3339, resets); err == nil && !ts.IsZero() {
				utc := ts.UTC()
				win.ResetAt = &utc
			}
		}
		q.Windows = append(q.Windows, win)
	}
	return q, nil
}

func (m *opencodeModule) scrubValues(credential, credRef string) []string {
	values := append([]string(nil), ScrubValues(credential)...)
	if m != nil && m.manager != nil && m.manager.Secrets != nil && credRef != "" {
		if raw, err := m.manager.Secrets.Get(credRef); err == nil {
			values = append(values, ScrubValues(raw)...)
		}
	}
	return values
}

func (m *opencodeModule) scrubError(err error, credential, credRef string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if values := m.scrubValues(credential, credRef); len(values) > 0 {
		msg = secret.ScrubText(msg, values...)
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = "usage probe failed"
	}
	if len(msg) > maxHostErrorLength {
		msg = msg[:maxHostErrorLength]
	}
	return errors.New(msg)
}

func sanitizeQuotaLabel(raw string, scrubValues []string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(scrubValues) > 0 {
		s = secret.ScrubText(s, scrubValues...)
	}
	if strings.Contains(s, secret.RedactedPlaceholder) {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > 80 {
		s = strings.TrimSpace(s[:80])
	}
	return s
}
