package api

// OpenCodeAuthMethodJSON describes one authentication method exposed by an
// installed OpenCode provider. Raw OAuth tokens are never represented here.
type OpenCodeAuthMethodJSON struct {
	Index int    `json:"index"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// OpenCodeModelSummaryJSON is the sanitized model catalog entry exposed by the
// control API for an OpenCode provider.
type OpenCodeModelSummaryJSON struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ContextWindow   int    `json:"contextWindow"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	Reasoning       bool   `json:"reasoning"`
	ToolCall        bool   `json:"toolCall"`
}

// OpenCodeProviderJSON describes one installed OpenCode v1 provider package.
// It intentionally carries no credential material.
type OpenCodeProviderJSON struct {
	ID             string                     `json:"id"`
	PackageName    string                     `json:"packageName"`
	Version        string                     `json:"version"`
	Source         string                     `json:"source"`
	Trusted        bool                       `json:"trusted"`
	Enabled        bool                       `json:"enabled"`
	ProviderID     string                     `json:"providerId"`
	DisplayName    string                     `json:"displayName"`
	BaseURL        string                     `json:"baseUrl"`
	Models         []OpenCodeModelSummaryJSON `json:"models"`
	AuthMethods    []OpenCodeAuthMethodJSON   `json:"authMethods"`
	HasUsage       bool                       `json:"hasUsage"`
	HasModelFilter bool                       `json:"hasModelFilter"`
	InstalledAt    string                     `json:"installedAt"`
	TrustedAt      string                     `json:"trustedAt"`
}

// OpenCodeProviderListResponse is returned by GET /v1/opencode-providers.
type OpenCodeProviderListResponse struct {
	Providers []OpenCodeProviderJSON `json:"providers"`
}

// OpenCodeInstallRequest is the body for POST /v1/opencode-providers.
type OpenCodeInstallRequest struct {
	Source  string         `json:"source"`
	Trust   bool           `json:"trust"`
	Enable  *bool          `json:"enable,omitempty"`
	Options map[string]any `json:"options,omitempty"`
}

// OpenCodeAuthStartRequest is the body for
// POST /v1/opencode-providers/{id}/auth/start.
type OpenCodeAuthStartRequest struct {
	PlanID      string `json:"planId,omitempty"`
	MethodIndex int    `json:"methodIndex"`
}

// OpenCodeAuthStartResponse is returned by
// POST /v1/opencode-providers/{id}/auth/start.
type OpenCodeAuthStartResponse struct {
	SessionID    string `json:"sessionId"`
	ProviderID   string `json:"providerId"`
	PlanID       string `json:"planId,omitempty"`
	URL          string `json:"url"`
	Instructions string `json:"instructions,omitempty"`
	// Method is the expected completion flow: "auto" waits for a browser
	// callback, while "code" expects the user to paste a redirect URL or code.
	Method string `json:"method"`
}

// OpenCodeAuthCompleteRequest is the body for
// POST /v1/opencode-providers/{id}/auth/complete.
type OpenCodeAuthCompleteRequest struct {
	SessionID string `json:"sessionId"`
	PlanID    string `json:"planId,omitempty"`
	Input     string `json:"input,omitempty"`
}

// OpenCodeAuthCompleteResponse is returned by
// POST /v1/opencode-providers/{id}/auth/complete. It reports only references
// and metadata; raw OAuth tokens never leave the daemon.
type OpenCodeAuthCompleteResponse struct {
	ProviderID      string   `json:"providerId"`
	PlanID          string   `json:"planId,omitempty"`
	CredentialRef   string   `json:"credentialRef"`
	AccountID       string   `json:"accountId,omitempty"`
	ExpiresAt       string   `json:"expiresAt,omitempty"`
	EligibleModels  []string `json:"eligibleModels"`
	PlanProvisioned bool     `json:"planProvisioned"`
}

// OpenCodeAuthCancelRequest is the body for
// POST /v1/opencode-providers/{id}/auth/cancel.
type OpenCodeAuthCancelRequest struct {
	SessionID string `json:"sessionId"`
}

// OpenCodeAuthLogoutRequest is the body for
// POST /v1/opencode-providers/{id}/auth/logout.
type OpenCodeAuthLogoutRequest struct {
	PlanID string `json:"planId"`
}

// OpenCodeModelsResponse is returned by
// GET /v1/opencode-providers/{id}/models.
type OpenCodeModelsResponse struct {
	ProviderID string   `json:"providerId"`
	PlanID     string   `json:"planId,omitempty"`
	Models     []string `json:"models"`
}

// OpenCodeAccountStatusJSON describes one authenticated OpenCode OAuth plan.
// It never includes raw access, refresh, or ID tokens.
type OpenCodeAccountStatusJSON struct {
	PlanID         string   `json:"planId"`
	ProviderID     string   `json:"providerId"`
	CredentialRef  string   `json:"credentialRef"`
	SignedIn       bool     `json:"signedIn"`
	AccountID      string   `json:"accountId,omitempty"`
	ExpiresAt      string   `json:"expiresAt,omitempty"`
	Expired        bool     `json:"expired"`
	EligibleModels []string `json:"eligibleModels"`
}

// OpenCodeAccountListResponse is returned by
// GET /v1/opencode-providers/accounts.
type OpenCodeAccountListResponse struct {
	Accounts []OpenCodeAccountStatusJSON `json:"accounts"`
}
