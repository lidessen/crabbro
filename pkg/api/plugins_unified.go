package api

import (
	"fmt"
	"regexp"
	"strings"
)

// Plugin interface identifiers and user-facing labels.
const (
	PluginInterfaceNative   = "native"
	PluginInterfaceOpenCode = "opencode"

	PluginInterfaceLabelNative   = "Crabbro native"
	PluginInterfaceLabelOpenCode = "OpenCode compatible"
)

// PluginSourceJSON describes where an installed plugin came from. Source is
// always derived from the raw recorded path/source, never from the interface.
type PluginSourceJSON struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Raw   string `json:"raw"`
}

// PluginTrustJSON describes the trust posture of an installed plugin.
// ExplicitTrustRequired is only true for plugins that require explicit trust.
type PluginTrustJSON struct {
	Status                string `json:"status"`
	Label                 string `json:"label"`
	Detail                string `json:"detail"`
	ExplicitTrustRequired bool   `json:"explicitTrustRequired"`
	Trusted               bool   `json:"trusted"`
	TrustedAt             string `json:"trustedAt,omitempty"`
}

// PluginAccessJSON describes what a plugin can access. Each capability is
// reported independently so callers never infer it from the interface label.
type PluginAccessJSON struct {
	Summary              string   `json:"summary"`
	Permissions          []string `json:"permissions"`
	AccountAccess        string   `json:"accountAccess"`
	RequestContentAccess string   `json:"requestContentAccess"`
	NetworkAccess        string   `json:"networkAccess"`
}

// UnifiedPluginJSON is one entry in the unified plugin list.
type UnifiedPluginJSON struct {
	Key            string                `json:"key"`
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Subtitle       string                `json:"subtitle"`
	Version        string                `json:"version"`
	Enabled        bool                  `json:"enabled"`
	Interface      string                `json:"interface"`
	InterfaceLabel string                `json:"interfaceLabel"`
	Source         PluginSourceJSON      `json:"source"`
	Trust          PluginTrustJSON       `json:"trust"`
	Access         PluginAccessJSON      `json:"access"`
	Native         *Plugin               `json:"native,omitempty"`
	OpenCode       *OpenCodeProviderJSON `json:"openCode,omitempty"`
}

// UnifiedPluginsResponse is returned by GET /v1/plugins. Plugins preserves the
// backward-compatible native plugin array while Items is the canonical unified
// list across every interface.
type UnifiedPluginsResponse struct {
	Plugins           []Plugin            `json:"plugins"`
	Items             []UnifiedPluginJSON `json:"items"`
	InterfaceFilter   string              `json:"interfaceFilter,omitempty"`
	NativeAvailable   bool                `json:"nativeAvailable"`
	OpenCodeAvailable bool                `json:"openCodeAvailable"`
	OpenCodeStatus    string              `json:"openCodeStatus"`
}

var npmPackagePattern = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9._-]*/)?[A-Za-z0-9][A-Za-z0-9._-]*(@[A-Za-z0-9][A-Za-z0-9._+-]*)?$`)

// ClassifyPluginSource classifies a raw plugin source or path into a stable
// source kind. It never consults the plugin interface or trust label.
func ClassifyPluginSource(raw string) PluginSourceJSON {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return PluginSourceJSON{Kind: "unknown", Label: "Unknown source", Raw: raw}
	}
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "builtin" || strings.HasPrefix(lower, "builtin:") || strings.HasPrefix(lower, "builtin/") || strings.HasPrefix(lower, "builtin@"):
		return PluginSourceJSON{Kind: "builtin", Label: "Builtin", Raw: raw}
	case strings.HasPrefix(lower, "github:") ||
		strings.HasPrefix(lower, "https://github.com/") ||
		strings.HasPrefix(lower, "http://github.com/") ||
		strings.HasPrefix(lower, "git@github.com:") ||
		strings.HasPrefix(lower, "github.com/"):
		return PluginSourceJSON{Kind: "github", Label: "GitHub", Raw: raw}
	case strings.HasPrefix(lower, "file://"):
		return PluginSourceJSON{Kind: "local", Label: "Local path", Raw: raw}
	case strings.HasPrefix(trimmed, "/") ||
		strings.HasPrefix(trimmed, "./") ||
		strings.HasPrefix(trimmed, "../") ||
		strings.HasPrefix(trimmed, "~/") ||
		strings.HasPrefix(trimmed, `~\`) ||
		strings.HasPrefix(trimmed, ".") ||
		hasDrivePrefix(trimmed):
		return PluginSourceJSON{Kind: "local", Label: "Local path", Raw: raw}
	case strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "git://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git+https://") ||
		strings.HasPrefix(lower, "git+ssh://"):
		return PluginSourceJSON{Kind: "url", Label: "URL", Raw: raw}
	case strings.HasPrefix(lower, "npm:") || npmPackagePattern.MatchString(trimmed):
		return PluginSourceJSON{Kind: "npm", Label: "npm package", Raw: raw}
	case strings.ContainsAny(trimmed, `/\`):
		return PluginSourceJSON{Kind: "local", Label: "Local path", Raw: raw}
	default:
		return PluginSourceJSON{Kind: "unknown", Label: "Unknown source", Raw: raw}
	}
}

func hasDrivePrefix(s string) bool {
	return len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func cloneStringsPreserveNil(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// BuildNativeUnifiedPlugin builds the unified view of a Crabbro native plugin.
// Access is derived strictly from the manifest permissions, never from the
// interface label.
func BuildNativeUnifiedPlugin(p Plugin) UnifiedPluginJSON {
	permissions := cloneStringsPreserveNil(p.Permissions)
	if permissions == nil {
		permissions = []string{}
	}
	hasSecrets := false
	hasQuotaFetch := false
	hasNativeAddon := false
	netDecls := make([]string, 0)
	for _, perm := range permissions {
		norm := strings.ToLower(strings.TrimSpace(perm))
		switch {
		case norm == "secrets:read":
			hasSecrets = true
		case norm == "quota:fetch":
			hasQuotaFetch = true
		case norm == "native":
			hasNativeAddon = true
		case norm == "net" || strings.HasPrefix(norm, "net:"):
			netDecls = append(netDecls, perm)
		}
	}
	accountAccess := "No account or secret access declared"
	if hasSecrets {
		accountAccess = "Declared secrets:read permission (scoped via broker)"
	}
	networkParts := make([]string, 0, 2)
	if hasQuotaFetch {
		networkParts = append(networkParts, "SSRF-validated Go-brokered quota HTTP fetches (quota:fetch)")
	}
	if len(netDecls) > 0 {
		networkParts = append(networkParts, fmt.Sprintf("manifest declaration only (%s); broker denies net.fetch", strings.Join(netDecls, ", ")))
	}
	networkAccess := "Direct outbound network blocked by plugin broker"
	if len(networkParts) > 0 {
		networkAccess = strings.Join(networkParts, "; ")
	}
	requestContentAccess := "Only explicit hook/tool payloads dispatched by Crabbro broker"
	if hasNativeAddon {
		const nativeNote = "native addon executes outside the JS worker sandbox (process isolation)"
		requestContentAccess += "; " + nativeNote
		networkAccess += "; " + nativeNote
	}
	summary := "Broker-mediated explicit dispatch only; no account or network access declared"
	if len(permissions) > 0 {
		summary = "Declared permissions: " + strings.Join(permissions, ", ")
	}

	isolationRaw := strings.TrimSpace(p.Isolation)
	isolation := strings.ToLower(isolationRaw)
	trustStatus := "isolated"
	trustLabel := "Manifest-governed"
	if hasNativeAddon {
		trustStatus = "native-addon"
		trustLabel = "Native addon (outside JS worker sandbox)"
	} else if isolation != "" {
		trustStatus = "sandboxed"
		switch isolation {
		case "worker":
			trustLabel = "Sandboxed (worker)"
		case "process":
			trustLabel = "Sandboxed (process)"
		default:
			trustLabel = "Sandboxed (" + isolationRaw + ")"
		}
	}
	detailParts := make([]string, 0, 3)
	if hasNativeAddon {
		detailParts = append(detailParts, "native permission declared: native addons execute outside the JS worker sandbox (process isolation)")
	}
	if isolationRaw != "" {
		detailParts = append(detailParts, "isolation="+isolationRaw)
	} else if !hasNativeAddon {
		detailParts = append(detailParts, "manifest-governed; no worker/process isolation recorded")
	}
	if p.FailureMode != "" {
		detailParts = append(detailParts, "failureMode="+p.FailureMode)
	}

	subtitle := firstNonEmpty(p.API, p.Entry)
	native := p
	native.Permissions = cloneStringsPreserveNil(p.Permissions)

	return UnifiedPluginJSON{
		Key:            "native:" + p.ID,
		ID:             p.ID,
		Name:           firstNonEmpty(p.Name, p.ID),
		Subtitle:       subtitle,
		Version:        p.Version,
		Enabled:        p.Enabled,
		Interface:      PluginInterfaceNative,
		InterfaceLabel: PluginInterfaceLabelNative,
		Source:         ClassifyPluginSource(p.Path),
		Trust: PluginTrustJSON{
			Status:                trustStatus,
			Label:                 trustLabel,
			Detail:                strings.Join(detailParts, "; "),
			ExplicitTrustRequired: false,
			Trusted:               true,
		},
		Access: PluginAccessJSON{
			Summary:              summary,
			Permissions:          permissions,
			AccountAccess:        accountAccess,
			RequestContentAccess: requestContentAccess,
			NetworkAccess:        networkAccess,
		},
		Native: &native,
	}
}

// BuildOpenCodeUnifiedPlugin builds the unified view of an OpenCode compatible
// provider. Its disclosed access is explicit and independent of the
// compatibility label.
func BuildOpenCodeUnifiedPlugin(p OpenCodeProviderJSON) UnifiedPluginJSON {
	status := "untrusted"
	label := "Untrusted (explicit trust required)"
	detail := "Explicit trust required before installation, authorization, or dispatch"
	if p.Trusted {
		status = "trusted"
		label = "Explicitly trusted"
		detail = "Explicit trust recorded for this provider package"
		if p.TrustedAt != "" {
			detail += " at " + p.TrustedAt
		}
	}
	displayName := firstNonEmpty(p.DisplayName, p.ProviderID, p.PackageName, p.ID)
	subtitle := p.PackageName
	if subtitle == "" || subtitle == displayName {
		subtitle = firstNonEmpty(p.ProviderID, p.ID)
	}
	openCode := p
	return UnifiedPluginJSON{
		Key:            "opencode:" + p.ID,
		ID:             p.ID,
		Name:           displayName,
		Subtitle:       subtitle,
		Version:        p.Version,
		Enabled:        p.Enabled,
		Interface:      PluginInterfaceOpenCode,
		InterfaceLabel: PluginInterfaceLabelOpenCode,
		Source:         ClassifyPluginSource(firstNonEmpty(p.Source, p.PackageName)),
		Trust: PluginTrustJSON{
			Status:                status,
			Label:                 label,
			Detail:                detail,
			ExplicitTrustRequired: true,
			Trusted:               p.Trusted,
			TrustedAt:             p.TrustedAt,
		},
		Access: PluginAccessJSON{
			Summary:              "Bound plan OAuth credentials (runs as Crabbro's OS user), routed request content, and direct outbound network access",
			Permissions:          []string{"account:bound-plan-secret", "requests:routed-plan-content", "network:direct-outbound"},
			AccountAccess:        "Crabbro supplies only the bound plan's OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro's OS user, so trusted provider code can also access files readable by that OS user",
			RequestContentAccess: "Full prompts, tool calls, and model responses for requests routed to plans using this provider",
			NetworkAccess:        "Arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic)",
		},
		OpenCode: &openCode,
	}
}

// NormalizeInterfaceFilter canonicalizes an interface filter query or CLI flag.
// An empty string or "all" maps to "" (no filter), "native" and "crabbro-native"
// map to "native", and "opencode" / "opencode-compatible" map to "opencode".
func NormalizeInterfaceFilter(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "", nil
	case "native", "crabbro-native":
		return PluginInterfaceNative, nil
	case "opencode", "opencode-compatible":
		return PluginInterfaceOpenCode, nil
	default:
		return "", fmt.Errorf("invalid interface filter %q: expected all, native, or opencode", raw)
	}
}
