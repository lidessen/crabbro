package api

import (
	"reflect"
	"strings"
	"testing"
)

func TestUnifiedPluginInterfaceConstants(t *testing.T) {
	if PluginInterfaceLabelNative != "Crabbro native" {
		t.Fatalf("native label = %q", PluginInterfaceLabelNative)
	}
	if PluginInterfaceLabelOpenCode != "OpenCode compatible" {
		t.Fatalf("opencode label = %q", PluginInterfaceLabelOpenCode)
	}
	if PluginInterfaceNative != "native" || PluginInterfaceOpenCode != "opencode" {
		t.Fatalf("interface constants = %q / %q", PluginInterfaceNative, PluginInterfaceOpenCode)
	}
}

func TestClassifyPluginSource(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		kind string
	}{
		{"empty", "", "unknown"},
		{"blank", "   ", "unknown"},
		{"builtin", "builtin", "builtin"},
		{"builtin prefix", "builtin:gateway", "builtin"},
		{"github prefix", "github:org/repo", "github"},
		{"github url", "https://github.com/org/repo", "github"},
		{"github scp", "git@github.com:org/repo.git", "github"},
		{"url", "https://example.com/plugin.tar.gz", "url"},
		{"git url", "git+https://example.com/plugin.git", "url"},
		{"absolute path", "/tmp/plugins/demo", "local"},
		{"relative dot path", "./plugins/demo", "local"},
		{"home path", "~/plugins/demo", "local"},
		{"file url", "file:///tmp/plugins/demo", "local"},
		{"windows path", `C:\plugins\demo`, "local"},
		{"npm prefix", "npm:left-pad", "npm"},
		{"scoped package", "@scope/plugin", "npm"},
		{"scoped versioned package", "@acme/opencode-provider@0.4.1", "npm"},
		{"bare package", "opencode-gemini-app", "npm"},
		{"unknown", "not a valid ??? source", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPluginSource(tc.raw)
			if got.Kind != tc.kind {
				t.Fatalf("ClassifyPluginSource(%q).Kind = %q, want %q", tc.raw, got.Kind, tc.kind)
			}
			if got.Raw != tc.raw {
				t.Fatalf("ClassifyPluginSource(%q).Raw = %q", tc.raw, got.Raw)
			}
			if strings.TrimSpace(got.Label) == "" {
				t.Fatalf("ClassifyPluginSource(%q) has empty label", tc.raw)
			}
		})
	}
}

func TestBuildNativeUnifiedPluginLegacyRecord(t *testing.T) {
	legacy := Plugin{ID: "legacy"}
	got := BuildNativeUnifiedPlugin(legacy)
	if got.Key != "native:legacy" || got.ID != "legacy" {
		t.Fatalf("key/id = %q / %q", got.Key, got.ID)
	}
	if got.Name != "legacy" {
		t.Fatalf("legacy name fallback = %q", got.Name)
	}
	if got.Interface != PluginInterfaceNative || got.InterfaceLabel != PluginInterfaceLabelNative {
		t.Fatalf("interface = %q / %q", got.Interface, got.InterfaceLabel)
	}
	if got.Source.Kind != "unknown" || got.Source.Raw != "" || got.Source.Label == "" {
		t.Fatalf("legacy source = %+v", got.Source)
	}
	if !got.Trust.Trusted || got.Trust.ExplicitTrustRequired {
		t.Fatalf("legacy trust = %+v", got.Trust)
	}
	if got.Trust.Status != "isolated" || got.Trust.Label != "Manifest-governed" {
		t.Fatalf("legacy trust status/label = %+v", got.Trust)
	}
	if got.Access.Permissions == nil || len(got.Access.Permissions) != 0 {
		t.Fatalf("legacy permissions must be non-nil empty slice: %#v", got.Access.Permissions)
	}
	if got.Access.AccountAccess != "No account or secret access declared" {
		t.Fatalf("legacy account access = %q", got.Access.AccountAccess)
	}
	if got.Access.RequestContentAccess != "Only explicit hook/tool payloads dispatched by Crabbro broker" {
		t.Fatalf("legacy request access = %q", got.Access.RequestContentAccess)
	}
	if got.Access.NetworkAccess != "Direct outbound network blocked by plugin broker" {
		t.Fatalf("legacy network access = %q", got.Access.NetworkAccess)
	}
	if got.Native == nil || got.OpenCode != nil {
		t.Fatalf("native pointer = %v opencode = %v", got.Native, got.OpenCode)
	}

	withPath := BuildNativeUnifiedPlugin(Plugin{ID: "local", Path: "/opt/crabbro/plugins/local"})
	if withPath.Source.Kind != "local" || withPath.Source.Raw != "/opt/crabbro/plugins/local" {
		t.Fatalf("path-only source = %+v", withPath.Source)
	}
}

func TestBuildNativeUnifiedPluginAccessFromPermissions(t *testing.T) {
	perms := []string{"secrets:read", "net:private", "quota:fetch", "fs:data"}
	p := Plugin{
		ID:          "alpha",
		Name:        "Alpha",
		Version:     "1.2.3",
		Path:        "github:org/alpha",
		Enabled:     true,
		Isolation:   "worker",
		FailureMode: "skip",
		Permissions: perms,
	}
	got := BuildNativeUnifiedPlugin(p)
	if got.Interface != PluginInterfaceNative || got.InterfaceLabel != PluginInterfaceLabelNative {
		t.Fatalf("interface = %q/%q", got.Interface, got.InterfaceLabel)
	}
	if got.Source.Kind != "github" || got.Source.Raw != "github:org/alpha" {
		t.Fatalf("source = %+v", got.Source)
	}
	if got.Trust.Status != "sandboxed" || got.Trust.Label != "Sandboxed (worker)" || !got.Trust.Trusted || got.Trust.ExplicitTrustRequired {
		t.Fatalf("trust = %+v", got.Trust)
	}
	if !strings.Contains(got.Trust.Detail, "isolation=worker") || !strings.Contains(got.Trust.Detail, "failureMode=skip") {
		t.Fatalf("trust detail = %q", got.Trust.Detail)
	}
	if !reflect.DeepEqual(got.Access.Permissions, perms) {
		t.Fatalf("permissions = %#v", got.Access.Permissions)
	}
	if got.Access.AccountAccess != "Declared secrets:read permission (scoped via broker)" {
		t.Fatalf("account access = %q", got.Access.AccountAccess)
	}
	if got.Access.RequestContentAccess != "Only explicit hook/tool payloads dispatched by Crabbro broker" {
		t.Fatalf("request access = %q", got.Access.RequestContentAccess)
	}
	if !strings.Contains(got.Access.NetworkAccess, "SSRF-validated Go-brokered quota HTTP fetches (quota:fetch)") {
		t.Fatalf("quota:fetch network access = %q", got.Access.NetworkAccess)
	}
	if !strings.Contains(got.Access.NetworkAccess, "manifest declaration only (net:private); broker denies net.fetch") {
		t.Fatalf("net:private network access = %q", got.Access.NetworkAccess)
	}
	if strings.Contains(got.Access.NetworkAccess, "Declared brokered network access") {
		t.Fatalf("must not claim net:private grants brokered network access: %q", got.Access.NetworkAccess)
	}
	if !strings.Contains(got.Access.Summary, "secrets:read") {
		t.Fatalf("access summary = %q", got.Access.Summary)
	}
	// The unified record must not alias the caller's permission slice.
	perms[0] = "mutated"
	if got.Access.Permissions[0] != "secrets:read" {
		t.Fatalf("permissions aliased caller slice: %#v", got.Access.Permissions)
	}

	netOnly := BuildNativeUnifiedPlugin(Plugin{ID: "net-only", Permissions: []string{"net", "net:private"}})
	if !strings.Contains(netOnly.Access.NetworkAccess, "manifest declaration only (net, net:private); broker denies net.fetch") {
		t.Fatalf("net-only network access = %q", netOnly.Access.NetworkAccess)
	}
	if strings.Contains(netOnly.Access.NetworkAccess, "quota:fetch") {
		t.Fatalf("net-only must not claim quota:fetch: %q", netOnly.Access.NetworkAccess)
	}

	nativeAddon := BuildNativeUnifiedPlugin(Plugin{
		ID:          "addon",
		Isolation:   "worker",
		Permissions: []string{"native"},
	})
	if nativeAddon.Trust.Status != "native-addon" || !strings.Contains(nativeAddon.Trust.Label, "outside JS worker sandbox") {
		t.Fatalf("native addon trust = %+v", nativeAddon.Trust)
	}
	if !strings.Contains(nativeAddon.Trust.Detail, "outside the JS worker sandbox (process isolation)") {
		t.Fatalf("native addon trust detail = %q", nativeAddon.Trust.Detail)
	}
	if !strings.Contains(nativeAddon.Access.RequestContentAccess, "outside the JS worker sandbox (process isolation)") {
		t.Fatalf("native addon request access = %q", nativeAddon.Access.RequestContentAccess)
	}
	if !strings.Contains(nativeAddon.Access.NetworkAccess, "outside the JS worker sandbox (process isolation)") {
		t.Fatalf("native addon network access = %q", nativeAddon.Access.NetworkAccess)
	}

	process := BuildNativeUnifiedPlugin(Plugin{ID: "beta", Isolation: "process"})
	if process.Trust.Label != "Sandboxed (process)" {
		t.Fatalf("process trust label = %q", process.Trust.Label)
	}
}

func TestBuildOpenCodeUnifiedPluginAccessAndTrust(t *testing.T) {
	p := OpenCodeProviderJSON{
		ID:          "oc-gemini",
		PackageName: "opencode-gemini-app",
		Version:     "2.0.0",
		Source:      "",
		Trusted:     false,
		Enabled:     true,
		ProviderID:  "gemini",
		DisplayName: "Gemini App",
		TrustedAt:   "",
	}
	got := BuildOpenCodeUnifiedPlugin(p)
	if got.Key != "opencode:oc-gemini" || got.ID != "oc-gemini" {
		t.Fatalf("key/id = %q/%q", got.Key, got.ID)
	}
	if got.Interface != PluginInterfaceOpenCode || got.InterfaceLabel != PluginInterfaceLabelOpenCode {
		t.Fatalf("interface = %q/%q", got.Interface, got.InterfaceLabel)
	}
	if got.Source.Kind != "npm" || got.Source.Raw != "opencode-gemini-app" {
		t.Fatalf("source fallback to package name = %+v", got.Source)
	}
	if got.Trust.Status != "untrusted" || got.Trust.Label != "Untrusted (explicit trust required)" || got.Trust.Trusted || !got.Trust.ExplicitTrustRequired {
		t.Fatalf("untrusted trust = %+v", got.Trust)
	}
	wantAccount := "Crabbro supplies only the bound plan's OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro's OS user, so trusted provider code can also access files readable by that OS user"
	if got.Access.AccountAccess != wantAccount {
		t.Fatalf("account access = %q", got.Access.AccountAccess)
	}
	if strings.Contains(strings.ToLower(got.Access.AccountAccess), "no access to other plans") {
		t.Fatalf("must not overstate OS-level isolation: %q", got.Access.AccountAccess)
	}
	if got.Access.RequestContentAccess != "Full prompts, tool calls, and model responses for requests routed to plans using this provider" {
		t.Fatalf("request access = %q", got.Access.RequestContentAccess)
	}
	if got.Access.NetworkAccess != "Arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic)" {
		t.Fatalf("network access = %q", got.Access.NetworkAccess)
	}
	if !reflect.DeepEqual(got.Access.Permissions, []string{"account:bound-plan-secret", "requests:routed-plan-content", "network:direct-outbound"}) {
		t.Fatalf("permissions = %#v", got.Access.Permissions)
	}
	if got.OpenCode == nil || got.Native != nil {
		t.Fatalf("pointers = opencode %v native %v", got.OpenCode, got.Native)
	}

	trusted := p
	trusted.Source = "github:org/provider"
	trusted.Trusted = true
	trusted.TrustedAt = "2026-01-01T00:00:00Z"
	tgot := BuildOpenCodeUnifiedPlugin(trusted)
	if tgot.Trust.Status != "trusted" || tgot.Trust.Label != "Explicitly trusted" || !tgot.Trust.Trusted || !tgot.Trust.ExplicitTrustRequired {
		t.Fatalf("trusted trust = %+v", tgot.Trust)
	}
	if tgot.Trust.TrustedAt != "2026-01-01T00:00:00Z" || !strings.Contains(tgot.Trust.Detail, "2026-01-01T00:00:00Z") {
		t.Fatalf("trusted detail/timestamp = %+v", tgot.Trust)
	}
	if tgot.Source.Kind != "github" || tgot.Source.Raw != "github:org/provider" {
		t.Fatalf("trusted source = %+v", tgot.Source)
	}
}

func TestUnifiedAccessIsIndependentOfInterfaceLabel(t *testing.T) {
	nativeNoAccess := BuildNativeUnifiedPlugin(Plugin{ID: "n"})
	openCode := BuildOpenCodeUnifiedPlugin(OpenCodeProviderJSON{ID: "o", Trusted: true})
	if nativeNoAccess.InterfaceLabel != "Crabbro native" {
		t.Fatalf("native label = %q", nativeNoAccess.InterfaceLabel)
	}
	if nativeNoAccess.Access.AccountAccess == openCode.Access.AccountAccess {
		t.Fatal("native and OpenCode access disclosures must differ")
	}
	if !strings.Contains(nativeNoAccess.Access.AccountAccess, "No account") {
		t.Fatalf("native account access inferred from label: %q", nativeNoAccess.Access.AccountAccess)
	}
	if !strings.Contains(nativeNoAccess.Access.NetworkAccess, "blocked by plugin broker") {
		t.Fatalf("native network access inferred from label: %q", nativeNoAccess.Access.NetworkAccess)
	}
	if !strings.Contains(openCode.Access.AccountAccess, "Crabbro supplies only the bound plan's OAuth credentials") || !strings.Contains(openCode.Access.AccountAccess, "OS user") {
		t.Fatalf("opencode account access = %q", openCode.Access.AccountAccess)
	}
	if !strings.Contains(openCode.Access.NetworkAccess, "direct outbound network connections") {
		t.Fatalf("opencode network access = %q", openCode.Access.NetworkAccess)
	}
	// Trust state changes do not rewrite access disclosure.
	untrusted := BuildOpenCodeUnifiedPlugin(OpenCodeProviderJSON{ID: "o", Trusted: false})
	if !reflect.DeepEqual(untrusted.Access, openCode.Access) {
		t.Fatalf("access depends on trust: %+v vs %+v", untrusted.Access, openCode.Access)
	}
}

func TestNormalizeInterfaceFilter(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"all", ""},
		{"ALL", ""},
		{"native", "native"},
		{"Crabbro-Native", "native"},
		{"opencode", "opencode"},
		{"OpenCode-Compatible", "opencode"},
		{" opencode ", "opencode"},
	}
	for _, tc := range cases {
		got, err := NormalizeInterfaceFilter(tc.raw)
		if err != nil {
			t.Fatalf("NormalizeInterfaceFilter(%q) error = %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeInterfaceFilter(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, raw := range []string{"bogus", "natives", "open-code"} {
		if _, err := NormalizeInterfaceFilter(raw); err == nil {
			t.Fatalf("NormalizeInterfaceFilter(%q) succeeded, want error", raw)
		}
	}
}
