// Package opencodeprovider hosts explicitly trusted OpenCode v1 provider
// plugins inside an isolated Bun subprocess and exposes them to the Crabbro
// gateway as provider modules.
package opencodeprovider

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"time"
)

// Sentinel errors returned by Manager for structured control-API mapping.
var (
	ErrTrustRequired   = errors.New("opencode provider package requires explicit trust")
	ErrNotFound        = errors.New("opencode provider package is not installed")
	ErrSessionNotFound = errors.New("opencode authentication session not found")
	ErrInvalidInput    = errors.New("invalid opencode request")
	ErrConflict        = errors.New("opencode credential conflict")
	ErrAuthFailed      = errors.New("authorization failed")
)

const (
	packagesDirName    = "packages"
	trustedFileName    = "trusted.json"
	modelCacheTTL      = 5 * time.Minute
	maxHostErrorLength = 500
)

// TrustedPackageRecord is the persisted description of one explicitly trusted
// OpenCode v1 provider package and its discovered provider metadata.
type TrustedPackageRecord struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Version           string            `json:"version,omitempty"`
	Source            string            `json:"source,omitempty"`
	Path              string            `json:"path"`
	Entry             string            `json:"entry"`
	Trusted           bool              `json:"trusted"`
	Enabled           bool              `json:"enabled"`
	Options           map[string]any    `json:"options,omitempty"`
	ProviderID        string            `json:"providerId"`
	DisplayName       string            `json:"displayName"`
	BaseURL           string            `json:"baseUrl,omitempty"`
	Models            []DiscoveredModel `json:"models,omitempty"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
	HasUsage          bool              `json:"hasUsage,omitempty"`
	HasModelFilter    bool              `json:"hasModelFilter,omitempty"`
	RawProviderConfig map[string]any    `json:"rawProviderConfig,omitempty"`
	InstalledAt       time.Time         `json:"installedAt"`
}

// EntryPath returns the absolute path of the package's ESM entry point.
func (r TrustedPackageRecord) EntryPath() string {
	if r.Path == "" || r.Entry == "" {
		return ""
	}
	return filepath.Join(r.Path, filepath.FromSlash(r.Entry))
}

func (r TrustedPackageRecord) clone() TrustedPackageRecord {
	out := r
	out.Options = cloneMap(r.Options)
	out.Models = append([]DiscoveredModel(nil), r.Models...)
	for i := range out.Models {
		out.Models[i].Modalities.Input = append([]string(nil), out.Models[i].Modalities.Input...)
		out.Models[i].Modalities.Output = append([]string(nil), out.Models[i].Modalities.Output...)
		out.Models[i].Variants = append([]string(nil), out.Models[i].Variants...)
	}
	out.AuthMethods = append([]AuthMethod(nil), r.AuthMethods...)
	out.RawProviderConfig = cloneMap(r.RawProviderConfig)
	return out
}

// DiscoveredModel describes one model declared by a provider plugin's config hook.
type DiscoveredModel struct {
	ID              string          `json:"id"`
	Name            string          `json:"name,omitempty"`
	ContextWindow   int             `json:"contextWindow,omitempty"`
	MaxOutputTokens int             `json:"maxOutputTokens,omitempty"`
	Reasoning       bool            `json:"reasoning,omitempty"`
	ToolCall        bool            `json:"toolCall,omitempty"`
	Modalities      ModelModalities `json:"modalities,omitempty"`
	Variants        []string        `json:"variants,omitempty"`
}

// ModelModalities lists supported input and output modalities for a model.
type ModelModalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

// AuthMethod describes one authentication method advertised by a provider plugin.
type AuthMethod struct {
	Index int    `json:"index"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// InspectResult carries the provider metadata discovered by invoking the
// package's config hook in the isolated host.
type InspectResult struct {
	ProviderID        string            `json:"providerId"`
	DisplayName       string            `json:"displayName"`
	BaseURL           string            `json:"baseUrl"`
	Models            []DiscoveredModel `json:"models"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
	HasUsage          bool              `json:"hasUsage"`
	HasModelFilter    bool              `json:"hasModelFilter"`
	RawProviderConfig map[string]any    `json:"rawProviderConfig,omitempty"`
}

// InstallRequest asks the manager to install a trusted provider package.
// Trust must be set explicitly; there is no implicit trust default.
type InstallRequest struct {
	Source  string         `json:"source"`
	Trust   bool           `json:"trust"`
	Options map[string]any `json:"options,omitempty"`
	Enabled *bool          `json:"enabled,omitempty"`
}

// LoginStartResult describes a started OAuth/API authorization flow.
type LoginStartResult struct {
	SessionID    string `json:"sessionId"`
	URL          string `json:"url"`
	Instructions string `json:"instructions,omitempty"`
	Method       string `json:"method"`
	ProviderID   string `json:"providerId,omitempty"`
	PackageID    string `json:"packageId,omitempty"`
}

// LoginCompleteResult reports the stored credential reference, non-secret
// account summary, and account-eligible models after a completed login.
type LoginCompleteResult struct {
	CredentialRef       string         `json:"credentialRef"`
	Account             AccountSummary `json:"account"`
	EligibleModels      []string       `json:"eligibleModels,omitempty"`
	EligibleModelsError string         `json:"eligibleModelsError,omitempty"`
	HasModelFilter      bool           `json:"hasModelFilter,omitempty"`
}

// AccountSummary contains only non-secret credential metadata.
type AccountSummary struct {
	Type       string `json:"type,omitempty"`
	AccountID  string `json:"accountId,omitempty"`
	Provider   string `json:"provider,omitempty"`
	ExpiresAt  int64  `json:"expiresAt,omitempty"`
	HasRefresh bool   `json:"hasRefresh,omitempty"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
}

// AccountStatus reports whether a plan's credential is present and its safe summary.
type AccountStatus struct {
	ProviderID    string         `json:"providerId"`
	PlanID        string         `json:"planId"`
	CredentialRef string         `json:"credentialRef"`
	Present       bool           `json:"present"`
	Summary       AccountSummary `json:"summary,omitempty"`
}

type hostInspectRequest struct {
	EntryPath string         `json:"entryPath"`
	Options   map[string]any `json:"options,omitempty"`
}

type hostInspectResponse struct {
	ProviderID        string            `json:"providerId"`
	DisplayName       string            `json:"displayName"`
	BaseURL           string            `json:"baseUrl"`
	Models            []DiscoveredModel `json:"models"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
	HasUsage          bool              `json:"hasUsage"`
	HasModelFilter    bool              `json:"hasModelFilter"`
	RawProviderConfig map[string]any    `json:"rawProviderConfig,omitempty"`
	Error             string            `json:"error,omitempty"`
}

type hostAuthStartRequest struct {
	PackageID   string         `json:"packageId"`
	EntryPath   string         `json:"entryPath"`
	Options     map[string]any `json:"options,omitempty"`
	MethodIndex int            `json:"methodIndex"`
}

type hostAuthStartResponse struct {
	SessionID    string `json:"sessionId"`
	URL          string `json:"url"`
	Instructions string `json:"instructions,omitempty"`
	Method       string `json:"method"`
	ProviderID   string `json:"providerId,omitempty"`
	Error        string `json:"error,omitempty"`
}

type hostAuthCompleteRequest struct {
	SessionID string `json:"sessionId"`
	Input     string `json:"input,omitempty"`
}

type authCallbackResult struct {
	Type      string `json:"type"`
	Refresh   string `json:"refresh,omitempty"`
	Access    string `json:"access,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Key       string `json:"key,omitempty"`
	Provider  string `json:"provider,omitempty"`
}

type hostAuthCompleteResponse struct {
	OK     bool               `json:"ok"`
	Result authCallbackResult `json:"result"`
	Error  string             `json:"error,omitempty"`
}

type hostAuthCancelRequest struct {
	SessionID string `json:"sessionId"`
}

type hostModelsRequest struct {
	PackageID     string         `json:"packageId"`
	EntryPath     string         `json:"entryPath"`
	Options       map[string]any `json:"options,omitempty"`
	ProviderID    string         `json:"providerId"`
	AccountHandle string         `json:"accountHandle"`
}

type hostModelsResponse struct {
	Models []string `json:"models"`
	Error  string   `json:"error,omitempty"`
}

type hostUsageRequest struct {
	PackageID     string         `json:"packageId"`
	EntryPath     string         `json:"entryPath"`
	Options       map[string]any `json:"options,omitempty"`
	ProviderID    string         `json:"providerId"`
	AccountHandle string         `json:"accountHandle"`
	Asked         bool           `json:"asked,omitempty"`
}

type usageWindow struct {
	Name     string   `json:"name"`
	Used     *float64 `json:"used,omitempty"`
	ResetsAt string   `json:"resetsAt,omitempty"`
}

type usageResult struct {
	Plan    string        `json:"plan,omitempty"`
	User    string        `json:"user,omitempty"`
	Windows []usageWindow `json:"windows,omitempty"`
	SignIn  string        `json:"signIn,omitempty"`
	Error   string        `json:"error,omitempty"`
}

type hostAccountInvalidateRequest struct {
	AccountHandle string `json:"accountHandle"`
}

type hostHealthResponse struct {
	OK         bool   `json:"ok"`
	PID        int    `json:"pid"`
	BunVersion string `json:"bunVersion"`
	Error      string `json:"error,omitempty"`
}

type hostStartConfig struct {
	SocketPath         string `json:"socketPath"`
	HostToken          string `json:"hostToken"`
	CallbackSocketPath string `json:"callbackSocketPath"`
	CallbackToken      string `json:"callbackToken"`
}

type authGetRequest struct {
	AccountHandle string `json:"accountHandle"`
}

type authGetResponse struct {
	Credential json.RawMessage `json:"credential"`
	Error      string          `json:"error,omitempty"`
}

type authSetRequest struct {
	AccountHandle string          `json:"accountHandle"`
	Credential    json.RawMessage `json:"credential"`
}

type authSetResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

const (
	hostHeaderPackageID     = "X-Crabbro-Package-Id"
	hostHeaderEntryPath     = "X-Crabbro-Entry-Path"
	hostHeaderProviderID    = "X-Crabbro-Provider-Id"
	hostHeaderAccountHandle = "X-Crabbro-Account-Handle"
	hostHeaderTargetURL     = "X-Crabbro-Target-URL"
	hostHeaderMethod        = "X-Crabbro-Method"
	hostHeaderOptions       = "X-Crabbro-Options"
)

// FetchRequest describes one streaming upstream request routed through a
// provider plugin's loader fetch implementation.
type FetchRequest struct {
	PackageID     string
	EntryPath     string
	ProviderID    string
	AccountHandle string
	TargetURL     string
	Method        string
	Headers       http.Header
	Body          []byte
	Options       map[string]any
}

type hostErrorResponse struct {
	Error string `json:"error"`
}

type diskState struct {
	Packages []TrustedPackageRecord `json:"packages"`
}

// Option configures a Manager.
type Option func(*Manager)

// WithBunEnsurer overrides how the manager locates the Bun binary.
func WithBunEnsurer(fn BunEnsurer) Option {
	return func(m *Manager) {
		if fn != nil {
			m.ensureBun = fn
		}
	}
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}
