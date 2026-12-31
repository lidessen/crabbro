package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/siwc"
	wireapi "github.com/lidessen/crabbro/pkg/api"
	apiclient "github.com/lidessen/crabbro/pkg/client"
)

var gatewayAuthRequest = doRequest

var gatewayAuthOpenBrowser = openGatewayAuthBrowser

const gatewayAuthUsage = "usage: crabbro gateway auth <providers|login|status|logout>"
const gatewayAuthLoginUsage = "login [provider-or-plan] [--method <oauth|api-key>] [--plan <plan-id>] [--stdin] [--no-browser] [--pretty] [--yes|-y]"
const gatewayAuthLoginFullUsage = "usage: crabbro gateway auth " + gatewayAuthLoginUsage
const gatewayAuthSessionSaved = "Gateway authentication session saved."

func gatewayAuth(cfg *clientConfig, args []string) error {
	if len(args) == 0 {
		return usageErrorf("usage.missing_argument", "%s", gatewayAuthUsage)
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprintln(cmdStdout(), gatewayAuthUsage+"\n  providers [--pretty]\n  "+gatewayAuthLoginUsage+"\n  status [--pretty]\n  logout <plan-id>")
		return nil
	case "providers":
		return gatewayAuthProvidersFor(cfg, args[1:], cmdStdout())
	case "status":
		return gatewayAuthStatus(cfg, args[1:])
	case "login":
		fs := flag.NewFlagSet("gateway auth login", flag.ContinueOnError)
		noBrowser := fs.Bool("no-browser", false, "Print the URL without opening a browser")
		method := fs.String("method", "", "Authentication method")
		planID := fs.String("plan", "", "Plan ID for a provider")
		stdin := fs.Bool("stdin", false, "Read API key from standard input")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		yes := fs.Bool("yes", false, "Confirm access disclosure without prompting")
		fs.BoolVar(yes, "y", false, "Confirm access disclosure without prompting (shorthand)")
		// The public syntax permits flags on either side of the plan ID.
		if err := parseFlags(fs, reorderFlags(fs, args[1:])); err != nil {
			if errors.Is(err, errHelpRequested) {
				fmt.Fprintln(cmdStdout(), gatewayAuthLoginFullUsage)
				return nil
			}
			return err
		}
		if fs.NArg() > 1 || (fs.NArg() == 1 && fs.Arg(0) == "") {
			return usageErrorf("usage.invalid_arguments", "%s", gatewayAuthLoginFullUsage)
		}
		usePretty := cfg.isPretty(*pretty)
		var planSet, methodSet bool
		fs.Visit(func(f *flag.Flag) {
			planSet = planSet || f.Name == "plan"
			methodSet = methodSet || f.Name == "method"
		})
		if planSet && *planID == "" {
			return usageErrorf("usage.invalid_value", "invalid gateway plan ID")
		}
		authKind := provider.AuthKind(*method)
		if authKind != "" || (fs.NArg() == 0 && methodSet) {
			if err := validateGatewayAuthMethod(authKind); err != nil {
				return err
			}
		}
		interactive := !*stdin && nonInteractiveReason(false) == ""
		ctx, cancel := context.WithTimeout(commandContext(), 5*time.Minute)
		defer cancel()
		if target := fs.Arg(0); target != "" {
			if handled, err := gatewayAuthOpenCodeLogin(ctx, cfg, target, *planID, authKind, *noBrowser, usePretty, cmdStdin(), cmdStdout(), *yes); handled {
				return err
			}
		}
		return gatewayAuthProvision(ctx, cfg, fs.Arg(0), *planID, authKind, *stdin, cmdStdin(), cmdStdout(), func(store siwc.Store, refs gatewaySIWCStatusEntry) error {
			return gatewayAuthLogin(ctx, siwc.Client{}, store, refs, cmdStdout(), interactive, !*noBrowser, openGatewayAuthBrowser, net.Listen)
		})
	case "logout":
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			fmt.Fprintln(cmdStdout(), "usage: crabbro gateway auth logout <plan-id>")
			return nil
		}
		logoutArgs := args[1:]
		if len(logoutArgs) > 0 && logoutArgs[0] == "--" {
			logoutArgs = logoutArgs[1:]
		} else {
			for _, a := range logoutArgs {
				if strings.HasPrefix(a, "-") {
					return flagUsageError(fmt.Errorf("flag provided but not defined: %s", a))
				}
			}
		}
		if len(logoutArgs) != 1 || strings.TrimSpace(logoutArgs[0]) == "" {
			return usageErrorf("usage.missing_argument", "usage: crabbro gateway auth logout <plan-id>")
		}
		planID := logoutArgs[0]
		if handled, err := gatewayAuthOpenCodeLogout(cfg, planID); handled {
			if err != nil {
				return err
			}
			if cfg.isJSON(false) {
				return json.NewEncoder(cmdStdout()).Encode(map[string]any{"loggedOut": true, "provider": "opencode", "plan": planID})
			}
			fmt.Fprintln(cmdStdout(), "OpenCode authentication session removed.")
			return nil
		}
		refs, err := gatewayAuthPlan(cfg, planID)
		if err != nil {
			return err
		}
		if err := gatewayAuthLogout(gatewayAuthStore(), refs); err != nil {
			return err
		}
		if cfg.isJSON(false) {
			return json.NewEncoder(cmdStdout()).Encode(map[string]any{"loggedOut": true, "provider": "siwc", "plan": planID, "hostIdPreserved": true})
		}
		fmt.Fprintln(cmdStdout(), "Gateway authentication session removed; host ID preserved.")
		return nil
	default:
		return unknownCommandError("gateway auth", args[0], []string{"providers", "login", "status", "logout"})
	}
}

func gatewayAuthProviders(args []string, out io.Writer) error {
	return gatewayAuthProvidersFor(nil, args, out)
}

func gatewayAuthProvidersFor(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway auth providers", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		if errors.Is(err, errHelpRequested) {
			_, printErr := fmt.Fprintln(out, "usage: crabbro gateway auth providers [--pretty]")
			return printErr
		}
		return err
	} else if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway auth providers [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	providers, _ := resolveCLIProviders(cfg)
	type entry struct {
		ID               string   `json:"id"`
		DisplayName      string   `json:"displayName"`
		Source           string   `json:"source,omitempty"`
		PluginID         string   `json:"pluginId,omitempty"`
		AuthMethods      []string `json:"authMethods"`
		DefaultBaseURL   string   `json:"defaultBaseUrl"`
		DefaultEndpoints []string `json:"defaultEndpoints"`
	}
	list := make([]entry, 0, len(providers))
	for _, p := range providers {
		e := entry{
			ID:               p.ID,
			DisplayName:      p.DisplayName,
			Source:           p.Source,
			PluginID:         p.PluginID,
			AuthMethods:      append([]string{}, p.AuthMethods...),
			DefaultBaseURL:   p.DefaultBaseURL,
			DefaultEndpoints: append([]string{}, p.DefaultEndpoints...),
		}
		if e.AuthMethods == nil {
			e.AuthMethods = []string{}
		}
		if e.DefaultEndpoints == nil {
			e.DefaultEndpoints = []string{}
		}
		list = append(list, e)
	}
	enc := json.NewEncoder(out)
	if usePretty {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(list)
}

func gatewayProvidersCmd(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway providers", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		if errors.Is(err, errHelpRequested) {
			_, printErr := fmt.Fprintln(out, "usage: crabbro gateway providers [--pretty]")
			return printErr
		}
		return err
	} else if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway providers [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	providers, _ := resolveCLIProviders(cfg)
	if !usePretty {
		return json.NewEncoder(out).Encode(shared.GatewayProviderListResponse{Providers: providers})
	}
	for _, p := range providers {
		src := p.Source
		if src == "" {
			src = "builtin"
		}
		if p.PluginID != "" {
			src = src + "(" + p.PluginID + ")"
		}
		eps := append([]string{}, p.DefaultEndpoints...)
		if len(eps) == 0 && len(p.Endpoints) > 0 {
			for k := range p.Endpoints {
				eps = append(eps, k)
			}
			sort.Strings(eps)
		}
		fmt.Fprintf(out, "%-18s %-20s source=%-24s auth=%s endpoints=%s\n",
			p.ID, p.DisplayName, src, strings.Join(p.AuthMethods, ","), strings.Join(eps, ","))
	}
	return nil
}

func listGatewayProvidersWithClient(cfg *clientConfig, ctx context.Context) ([]shared.GatewayProviderStatus, error) {
	c, err := cfg.apiClient()
	if err != nil {
		return nil, err
	}
	return c.ListGatewayProviders(ctx)
}

func resolveCLIProviders(cfg *clientConfig) ([]shared.GatewayProviderStatus, *provider.Registry) {
	reg := offlineCLIProviderRegistry(cfg != nil)
	if cfg != nil && (cfg.UDS != "" || cfg.TCP != "") {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		items, err := listGatewayProvidersWithClient(cfg, ctx)
		cancel()
		if err == nil {
			for _, item := range items {
				if item.Source == "plugin" {
					if _, exists := reg.LookupModule(item.ID); !exists {
						spec := providerSpecFromStatus(item)
						owner := item.PluginID
						if owner == "" {
							owner = item.ID
						}
						_ = reg.RegisterPluginProvider(owner, spec)
					}
				}
			}
			return items, reg
		}
	}
	specs := reg.List()
	out := make([]shared.GatewayProviderStatus, 0, len(specs))
	for _, p := range specs {
		methods := make([]string, 0, len(p.PluginAuthMethods))
		for _, m := range gatewayLoginMethods(p) {
			methods = append(methods, string(m))
		}
		if len(methods) == 0 {
			for _, m := range p.PluginAuthMethods {
				methods = append(methods, string(m.Kind))
			}
		}
		defEndpoints := append([]string{}, p.DefaultEndpoints...)
		if defEndpoints == nil {
			defEndpoints = []string{}
		}
		item := shared.GatewayProviderStatus{
			ID:               p.ID,
			DisplayName:      p.DisplayName,
			Source:           "builtin",
			AuthMethods:      methods,
			DefaultBaseURL:   p.DefaultBaseURL,
			DefaultEndpoints: defEndpoints,
			DefaultModels:    append([]string(nil), p.DefaultModels...),
			NativeAnthropic:  p.Quirks.NativeAnthropic,
		}
		if owner, isPlugin := reg.Owner(p.ID); isPlugin {
			item.Source = "plugin"
			item.PluginID = owner
		}
		if len(p.Endpoints) > 0 {
			eps := make(map[string]shared.GatewayProviderEndpoint, len(p.Endpoints))
			for proto, ep := range p.Endpoints {
				eps[proto] = shared.GatewayProviderEndpoint{
					BaseURL:    ep.BaseURL,
					AuthHeader: ep.AuthHeader,
					AuthPrefix: ep.AuthPrefix,
					APIVersion: ep.APIVersion,
				}
			}
			item.Endpoints = eps
		}
		out = append(out, item)
	}
	return out, reg
}

func offlineCLIProviderRegistry(includeInstalled bool) *provider.Registry {
	reg := provider.NewRegistry()
	if !includeInstalled {
		return reg
	}
	installedPath := filepath.Join(expandPath("~/.crabbro"), "plugins", "installed.json")
	b, err := os.ReadFile(installedPath)
	if err != nil {
		return reg
	}
	var state struct {
		Packages []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		} `json:"packages"`
		Providers map[string][]provider.ProviderSpec `json:"providers"`
	}
	if json.Unmarshal(b, &state) != nil {
		return reg
	}
	for _, pkg := range state.Packages {
		if !pkg.Enabled {
			continue
		}
		if specs := state.Providers[pkg.ID]; len(specs) > 0 {
			_ = reg.RegisterPluginProviders(pkg.ID, specs)
		}
	}
	return reg
}

func providerSpecFromStatus(item shared.GatewayProviderStatus) provider.ProviderSpec {
	spec := provider.ProviderSpec{
		ID:               item.ID,
		DisplayName:      item.DisplayName,
		DefaultBaseURL:   item.DefaultBaseURL,
		DefaultEndpoints: append([]string(nil), item.DefaultEndpoints...),
		DefaultModels:    append([]string(nil), item.DefaultModels...),
		Quirks:           provider.ProviderQuirks{NativeAnthropic: item.NativeAnthropic},
	}
	for _, k := range item.AuthMethods {
		spec.PluginAuthMethods = append(spec.PluginAuthMethods, provider.AuthMethodSpec{Kind: provider.AuthKind(k)})
	}
	if len(item.Endpoints) > 0 {
		spec.Endpoints = make(map[string]provider.EndpointDefault, len(item.Endpoints))
		for proto, ep := range item.Endpoints {
			spec.Endpoints[proto] = provider.EndpointDefault{
				BaseURL:    ep.BaseURL,
				AuthHeader: ep.AuthHeader,
				AuthPrefix: ep.AuthPrefix,
				APIVersion: ep.APIVersion,
			}
		}
	}
	if len(item.Models) > 0 {
		spec.Models = make(map[string]provider.ModelDefault, len(item.Models))
		for id, mod := range item.Models {
			spec.Models[id] = provider.ModelDefault{
				Endpoints:       append([]string(nil), mod.Endpoints...),
				Tier:            mod.Tier,
				CodingScore:     mod.CodingScore,
				ContextWindow:   mod.ContextWindow,
				MaxOutputTokens: mod.MaxOutputTokens,
				CacheTTL:        mod.CacheTTL,
			}
		}
	}
	return spec
}

var (
	errGatewayPlanNotFound = errors.New("gateway plan not found")
	errGatewayPlanNotSIWC  = errors.New("gateway plan does not use account authentication")
)

func gatewayAuthLogout(store siwc.Store, refs gatewaySIWCStatusEntry) error {
	if refs.SessionRef == refs.HostIDRef || secret.ValidRef(refs.SessionRef) != nil || secret.ValidRef(refs.HostIDRef) != nil {
		return errors.New("invalid gateway authentication references")
	}
	if err := store.Delete(refs.SessionRef); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("delete gateway authentication session failed")
	}
	return nil
}

func gatewayAuthStore() siwc.Store {
	return siwc.Store{Secrets: secret.New(filepath.Join(expandPath("~/.crabbro"), "secrets"))}
}

func gatewayAuthPlan(cfg *clientConfig, id string) (gatewaySIWCStatusEntry, error) {
	resp, err := gatewayAuthRequest(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		// Provider login can provision a local plan while the daemon is unavailable.
		return gatewaySIWCStatusEntry{}, fmt.Errorf("fetch gateway plans failed: %w", errGatewayPlanNotFound)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return gatewaySIWCStatusEntry{}, fmt.Errorf("fetch gateway plans: HTTP %d", resp.StatusCode)
	}
	var data struct {
		Plans *[]struct {
			ID   string          `json:"id"`
			SIWC json.RawMessage `json:"siwc"`
		} `json:"plans"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data) != nil || data.Plans == nil {
		return gatewaySIWCStatusEntry{}, errors.New("invalid gateway plans response")
	}
	var found *gatewaySIWCStatusEntry
	for _, p := range *data.Plans {
		if p.ID != id {
			continue
		}
		if found != nil {
			return gatewaySIWCStatusEntry{}, errors.New("duplicate gateway plan")
		}
		if len(p.SIWC) == 0 {
			return gatewaySIWCStatusEntry{}, errors.New("gateway plans response does not include SIWC metadata; daemon update required")
		}
		var refs struct {
			SessionRef string `json:"sessionRef"`
			HostIDRef  string `json:"hostIdRef"`
		}
		if string(p.SIWC) == "null" {
			return gatewaySIWCStatusEntry{}, errGatewayPlanNotSIWC
		}
		if json.Unmarshal(p.SIWC, &refs) != nil || secret.ValidRef(refs.SessionRef) != nil || secret.ValidRef(refs.HostIDRef) != nil || refs.SessionRef == refs.HostIDRef {
			return gatewaySIWCStatusEntry{}, errors.New("invalid gateway authentication references")
		}
		found = &gatewaySIWCStatusEntry{PlanID: p.ID, SessionRef: refs.SessionRef, HostIDRef: refs.HostIDRef}
	}
	if found == nil {
		return gatewaySIWCStatusEntry{}, errGatewayPlanNotFound
	}
	return *found, nil
}

func openGatewayAuthBrowser(ctx context.Context, authURL string) error {
	var command string
	switch runtime.GOOS {
	case "darwin":
		command = "open"
	case "linux":
		command = "xdg-open"
	default:
		return errors.New("browser opening is unavailable")
	}
	cmd := exec.CommandContext(ctx, command, authURL)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// gatewayAuthCanceledError preserves the exact user-facing message while
// wrapping the context cause so callers can distinguish cancellation from
// timeout with errors.Is.
type gatewayAuthCanceledError struct{ cause error }

func (e gatewayAuthCanceledError) Error() string {
	return "gateway authentication canceled or timed out"
}

func (e gatewayAuthCanceledError) Unwrap() error {
	if e.cause == nil {
		return context.Canceled
	}
	return e.cause
}

func gatewayAuthLogin(ctx context.Context, client siwc.Client, store siwc.Store, refs gatewaySIWCStatusEntry, out io.Writer, animate, launch bool, openBrowser func(context.Context, string) error, listen func(string, string) (net.Listener, error)) (err error) {
	hostID, err := store.HostID(refs.HostIDRef)
	if err != nil {
		return errors.New("prepare gateway host ID failed")
	}
	d, err := client.Discover(ctx)
	if err != nil {
		return errors.New("gateway authentication discovery failed")
	}
	listener, err := listen("tcp", "127.0.0.1:0")
	if err != nil {
		return errors.New("start authentication callback listener failed")
	}
	defer listener.Close()
	redirect := "http://" + listener.Addr().String() + "/callback"
	// An empty client ID triggers SIWC dynamic registration during authorization.
	authURL, attempt, err := d.AuthorizationURL(redirect, hostID, "Crabbro", "")
	if err != nil {
		return errors.New("prepare gateway authorization failed")
	}
	type result struct {
		callback siwc.Callback
		err      error
	}
	callbacks := make(chan result, 1)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cb, err := attempt.ValidateCallback(r)
		if err != nil {
			http.Error(w, "Invalid authorization callback", http.StatusBadRequest)
			return
		}
		select {
		case callbacks <- result{callback: cb}:
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintln(w, "Authorization received. You may close this window.")
	})
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	defer server.Close()
	if _, err := fmt.Fprintf(out, "Open this URL to authorize Crabbro:\n%s\n", authURL); err != nil {
		return errors.New("print authorization URL failed")
	}
	if launch && openBrowser(ctx, authURL) != nil {
		fmt.Fprintln(out, "Could not open a browser; open the URL above manually.")
	}
	spinner := tuiSpinnerStart(ctx, tuiPromptWriter(out), animate, "Waiting for browser authorization...")
	defer func() {
		spinner.Finish(err)
	}()
	select {
	case <-ctx.Done():
		cause := ctx.Err()
		if errors.Is(cause, context.Canceled) {
			cause = context.Canceled
		}
		return gatewayAuthCanceledError{cause: cause}
	case <-serveErr:
		return errors.New("authentication callback listener stopped")
	case result := <-callbacks:
		tokens, exchangeErr := client.Exchange(ctx, d, attempt, result.callback)
		if exchangeErr != nil || tokens.IDToken == "" || !tokens.GrantedDirect() {
			return errors.New("gateway authentication exchange or verification failed")
		}
		if saveErr := store.Save(refs.SessionRef, tokens); saveErr != nil {
			return errors.New("save gateway authentication session failed")
		}
		return nil
	}
}

func matchOpenCodeProvider(providers []wireapi.OpenCodeProviderJSON, target string) (wireapi.OpenCodeProviderJSON, bool) {
	for _, p := range providers {
		for _, candidate := range []string{p.ID, p.ProviderID, p.PackageName} {
			if candidate != "" && strings.EqualFold(candidate, target) {
				return p, true
			}
		}
	}
	return wireapi.OpenCodeProviderJSON{}, false
}

func selectOpenCodeAuthMethod(methods []wireapi.OpenCodeAuthMethodJSON, noBrowser bool) int {
	if len(methods) == 0 {
		return 0
	}
	wanted := "auto"
	if noBrowser {
		wanted = "code"
	}
	for _, m := range methods {
		if strings.EqualFold(m.Type, wanted) {
			return m.Index
		}
	}
	if !noBrowser {
		for _, m := range methods {
			if strings.EqualFold(m.Type, "code") {
				return m.Index
			}
		}
	}
	return methods[0].Index
}

func cancelOpenCodeAuth(api *apiclient.Client, providerKey, sessionID string) {
	if sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = api.CancelOpenCodeAuth(ctx, providerKey, wireapi.OpenCodeAuthCancelRequest{SessionID: sessionID})
}

// openCodeControlAPIConfigured reports whether the CLI config names a control
// API endpoint. Tests and embedders with a zero clientConfig stay offline
// instead of inheriting the default daemon socket/TCP address.
func openCodeControlAPIConfigured(cfg *clientConfig) bool {
	return cfg != nil && (cfg.UDS != "" || cfg.TCP != "")
}

// openCodeServiceUnavailable reports whether a discovery/status error means the
// daemon's OpenCode service is explicitly unavailable or the daemon is offline.
// Real errors (for example HTTP 500 or malformed responses) must be surfaced.
func openCodeServiceUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *apiclient.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusServiceUnavailable
	}
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, net.ErrClosed)
}

// sanitizeOpenCodePlanID mirrors cmd/crabbrod/opencode.go's sanitizePlanID so
// omitted --plan resolves to the exact same default plan ID during first-auth
// detection.
func sanitizeOpenCodePlanID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], "-")
	}
	return out
}

func readGatewayAuthLineContext(ctx context.Context, input io.Reader, limit int) ([]byte, bool, error) {
	type lineResult struct {
		line []byte
		err  error
	}
	lineCh := make(chan lineResult, 1)
	go func() {
		line, err := readGatewayAuthLine(input, limit)
		lineCh <- lineResult{line: line, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, true, nil
	case res := <-lineCh:
		return res.line, false, res.err
	}
}

// gatewayAuthOpenCodeLogin runs the OpenCode OAuth flow when target names an
// installed trusted OpenCode provider. It returns handled=false when the target
// should fall through to the existing gateway provider/plan login flow.
func gatewayAuthOpenCodeLogin(ctx context.Context, cfg *clientConfig, target, planID string, method provider.AuthKind, noBrowser, pretty bool, input io.Reader, out io.Writer, yes ...bool) (bool, error) {
	if target == "" || !openCodeControlAPIConfigured(cfg) {
		return false, nil
	}
	api, err := cfg.apiClient()
	if err != nil {
		return true, err
	}
	queryCtx, cancelQuery := context.WithTimeout(ctx, 2*time.Second)
	providers, err := api.ListOpenCodeProviders(queryCtx)
	cancelQuery()
	if err != nil {
		if openCodeServiceUnavailable(err) {
			return false, nil
		}
		return true, fmt.Errorf("list OpenCode providers: %w", err)
	}
	ocp, found := matchOpenCodeProvider(providers, target)
	if !found {
		return false, nil
	}
	if !ocp.Trusted {
		return true, fmt.Errorf("OpenCode provider %q is installed but not trusted; reinstall with --trust before signing in", ocp.ID)
	}
	if method != "" && method != provider.OAuthSIWC {
		return true, errors.New("OpenCode providers use OAuth login; omit --method or use --method oauth")
	}
	providerKey := ocp.ID
	if providerKey == "" {
		providerKey = ocp.ProviderID
	}
	if providerKey == "" {
		return true, errors.New("OpenCode provider has no id")
	}
	providerID := ocp.ProviderID
	if providerID == "" {
		providerID = providerKey
	}
	effectivePlanID := strings.TrimSpace(planID)
	if effectivePlanID == "" {
		effectivePlanID = sanitizeOpenCodePlanID(providerID)
	}
	assumeYes := len(yes) > 0 && yes[0]
	firstAuthorization := true
	accountCtx, cancelAccounts := context.WithTimeout(ctx, 2*time.Second)
	accounts, accountsErr := api.ListOpenCodeAccounts(accountCtx)
	cancelAccounts()
	if accountsErr == nil {
		for _, acct := range accounts {
			if !acct.SignedIn {
				continue
			}
			if acct.ProviderID == providerID && acct.PlanID == effectivePlanID {
				firstAuthorization = false
				break
			}
		}
	}
	displayName := ocp.DisplayName
	if displayName == "" {
		displayName = ocp.ProviderID
	}
	if displayName == "" {
		displayName = providerKey
	}
	planLabel := effectivePlanID
	if planLabel == "" {
		planLabel = "(auto)"
	}
	disclosure := func() error {
		return writeOpenCodeAccessDisclosure(out, fmt.Sprintf("Access disclosure before authorizing %s for plan %s:", displayName, planLabel))
	}
	if firstAuthorization && !assumeYes {
		action := fmt.Sprintf("authorize %s for plan %s", displayName, planLabel)
		// Fail closed before emitting any stdout prose when the unified gate
		// rejects an unconfirmed non-interactive invocation (for example
		// --json, redirected stdin, or CI). Interactive callers still see the
		// full disclosure before the /dev/tty confirmation control.
		if reason := nonInteractiveReason(false); reason != "" {
			return true, confirmationRequiredError(action, reason)
		}
		if err := disclosure(); err != nil {
			return true, err
		}
		if err := requireConfirmation(ctx, action, false); err != nil {
			return true, err
		}
	} else if err := disclosure(); err != nil {
		return true, err
	}
	startResp, err := api.StartOpenCodeAuth(ctx, providerKey, wireapi.OpenCodeAuthStartRequest{
		PlanID:      planID,
		MethodIndex: selectOpenCodeAuthMethod(ocp.AuthMethods, noBrowser),
	})
	if err != nil {
		return true, fmt.Errorf("start OpenCode authentication: %w", err)
	}
	completed := false
	defer func() {
		if !completed {
			cancelOpenCodeAuth(api, providerKey, startResp.SessionID)
		}
	}()
	if startResp.URL != "" {
		if _, err := fmt.Fprintf(out, "Open this URL to authorize %s:\n%s\n", displayName, startResp.URL); err != nil {
			return true, err
		}
	}
	if startResp.Instructions != "" {
		if _, err := fmt.Fprintln(out, startResp.Instructions); err != nil {
			return true, err
		}
	}
	mode := startResp.Method
	if mode == "" {
		if noBrowser {
			mode = "code"
		} else {
			mode = "auto"
		}
	}
	if mode == "auto" && !noBrowser && startResp.URL != "" {
		if gatewayAuthOpenBrowser(ctx, startResp.URL) != nil {
			if _, err := fmt.Fprintln(out, "Could not open a browser; open the URL above manually."); err != nil {
				return true, err
			}
		}
	}
	effectivePlan := planID
	if startResp.PlanID != "" {
		effectivePlan = startResp.PlanID
	}
	completeReq := wireapi.OpenCodeAuthCompleteRequest{
		SessionID: startResp.SessionID,
		PlanID:    effectivePlan,
	}
	if mode == "code" {
		if _, err := fmt.Fprint(tuiPromptWriter(out), "Paste the redirect URL or authorization code: "); err != nil {
			return true, err
		}
		line, canceled, readErr := readGatewayAuthLineContext(ctx, input, 65536)
		if canceled {
			if ctx.Err() != nil {
				return true, fmt.Errorf("OpenCode authentication canceled or timed out: %w", ctx.Err())
			}
			return true, fmt.Errorf("OpenCode authentication canceled or timed out: %w", context.Canceled)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return true, fmt.Errorf("read OpenCode authorization code: %w", readErr)
		}
		completeReq.Input = strings.TrimSpace(string(line))
		if completeReq.Input == "" {
			return true, errors.New("OpenCode authorization code is required")
		}
	}
	completeResp, err := api.CompleteOpenCodeAuth(ctx, providerKey, completeReq)
	if err != nil {
		if ctx.Err() != nil {
			return true, fmt.Errorf("OpenCode authentication canceled or timed out: %w", ctx.Err())
		}
		return true, fmt.Errorf("complete OpenCode authentication: %w", err)
	}
	completed = true
	if err := writeOpenCodeAuthSummary(out, ocp, providerKey, effectivePlan, completeResp, pretty); err != nil {
		return true, err
	}
	return true, nil
}

func writeOpenCodeAuthSummary(out io.Writer, ocp wireapi.OpenCodeProviderJSON, providerKey, effectivePlan string, resp wireapi.OpenCodeAuthCompleteResponse, pretty bool) error {
	planOut := resp.PlanID
	if planOut == "" {
		planOut = effectivePlan
	}
	providerOut := resp.ProviderID
	if providerOut == "" {
		providerOut = ocp.ProviderID
	}
	if providerOut == "" {
		providerOut = providerKey
	}
	// Use the shared Rail skeleton so auth summaries match every other
	// interactive flow (header, ruled fields, settled footer).
	rail := newTUIRailWriter(out)
	if err := rail.header("OpenCode authentication saved."); err != nil {
		return err
	}
	if planOut != "" {
		if err := rail.line("Plan: " + planOut); err != nil {
			return err
		}
	}
	if err := rail.line("Provider: " + providerOut); err != nil {
		return err
	}
	if resp.AccountID != "" {
		if err := rail.line("Account: " + resp.AccountID); err != nil {
			return err
		}
	}
	if len(resp.EligibleModels) == 0 {
		if err := rail.line("Eligible models: none"); err != nil {
			return err
		}
	} else if err := rail.line("Eligible models: " + strings.Join(resp.EligibleModels, ", ")); err != nil {
		return err
	}
	return rail.footer(tuiStatusSuccess, "Authentication saved.")
}

type gatewayOpenCodeStatusEntry struct {
	PlanID         string   `json:"planId"`
	ProviderID     string   `json:"providerId"`
	Source         string   `json:"source"`
	SignedIn       bool     `json:"signedIn"`
	AccountID      string   `json:"accountId,omitempty"`
	ExpiresAt      string   `json:"expiresAt,omitempty"`
	Expired        bool     `json:"expired"`
	EligibleModels []string `json:"eligibleModels"`
}

func gatewayAuthStatus(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("gateway auth status", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway auth status [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	resp, err := gatewayAuthRequest(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return fmt.Errorf("fetch gateway plans: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("fetch gateway plans: HTTP %d", resp.StatusCode)
	}
	accounts, err := fetchOpenCodeAccounts(cfg)
	if err != nil {
		return fmt.Errorf("list OpenCode accounts: %w", err)
	}
	return renderGatewayAuthStatus(cmdStdout(), resp.Body, accounts, usePretty)
}

func fetchOpenCodeAccounts(cfg *clientConfig) ([]wireapi.OpenCodeAccountStatusJSON, error) {
	if !openCodeControlAPIConfigured(cfg) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := cfg.apiClient()
	if err != nil {
		return nil, err
	}
	accounts, err := c.ListOpenCodeAccounts(ctx)
	if err != nil {
		if openCodeServiceUnavailable(err) {
			return nil, nil
		}
		return nil, err
	}
	return accounts, nil
}

func parseGatewaySIWCStatus(body io.Reader) ([]gatewaySIWCStatusEntry, error) {
	var out struct {
		Plans *[]struct {
			ID      string          `json:"id"`
			Healthy bool            `json:"healthy"`
			SIWC    json.RawMessage `json:"siwc"`
		} `json:"plans"`
	}
	if err := json.NewDecoder(body).Decode(&out); err != nil || out.Plans == nil {
		return nil, fmt.Errorf("invalid gateway plans response")
	}
	entries := make([]gatewaySIWCStatusEntry, 0)
	for _, p := range *out.Plans {
		if len(p.SIWC) == 0 {
			return nil, fmt.Errorf("gateway plans response does not include SIWC metadata; daemon update required")
		}
		if string(p.SIWC) == "null" {
			continue
		}
		var refs struct {
			SessionRef string `json:"sessionRef"`
			HostIDRef  string `json:"hostIdRef"`
		}
		if err := json.Unmarshal(p.SIWC, &refs); err != nil || p.ID == "" || refs.SessionRef == "" || refs.HostIDRef == "" {
			return nil, fmt.Errorf("invalid SIWC metadata in gateway plans response")
		}
		entries = append(entries, gatewaySIWCStatusEntry{p.ID, refs.SessionRef, refs.HostIDRef, p.Healthy})
	}
	return entries, nil
}

func renderGatewayAuthStatus(w io.Writer, body io.Reader, accounts []wireapi.OpenCodeAccountStatusJSON, pretty bool) error {
	entries, err := parseGatewaySIWCStatus(body)
	if err != nil {
		return err
	}
	openCodeEntries := make([]gatewayOpenCodeStatusEntry, 0, len(accounts))
	for _, a := range accounts {
		models := append([]string{}, a.EligibleModels...)
		if models == nil {
			models = []string{}
		}
		openCodeEntries = append(openCodeEntries, gatewayOpenCodeStatusEntry{
			PlanID:         a.PlanID,
			ProviderID:     a.ProviderID,
			Source:         "opencode",
			SignedIn:       a.SignedIn,
			AccountID:      a.AccountID,
			ExpiresAt:      a.ExpiresAt,
			Expired:        a.Expired,
			EligibleModels: models,
		})
	}
	if pretty {
		if len(entries) == 0 && len(openCodeEntries) == 0 {
			_, err := fmt.Fprintln(w, "no gateway authentication plans configured")
			return err
		}
		for _, p := range entries {
			if _, err := fmt.Fprintf(w, "planId=%s sessionRef=%s hostIdRef=%s healthy=%t\n", p.PlanID, p.SessionRef, p.HostIDRef, p.Healthy); err != nil {
				return err
			}
		}
		for _, e := range openCodeEntries {
			if _, err := fmt.Fprintf(w, "planId=%s providerId=%s source=opencode signedIn=%t", e.PlanID, e.ProviderID, e.SignedIn); err != nil {
				return err
			}
			if e.AccountID != "" {
				if _, err := fmt.Fprintf(w, " accountId=%s", e.AccountID); err != nil {
					return err
				}
			}
			if e.ExpiresAt != "" {
				if _, err := fmt.Fprintf(w, " expiresAt=%s", e.ExpiresAt); err != nil {
					return err
				}
			}
			models := e.EligibleModels
			if len(models) == 0 {
				models = []string{"none"}
			}
			if _, err := fmt.Fprintf(w, " expired=%t eligibleModels=%s\n", e.Expired, strings.Join(models, ",")); err != nil {
				return err
			}
		}
		return nil
	}
	if len(openCodeEntries) == 0 {
		return json.NewEncoder(w).Encode(entries)
	}
	out := make([]any, 0, len(entries)+len(openCodeEntries))
	for _, e := range entries {
		out = append(out, e)
	}
	for _, e := range openCodeEntries {
		out = append(out, e)
	}
	return json.NewEncoder(w).Encode(out)
}

func gatewayAuthOpenCodeLogout(cfg *clientConfig, planID string) (bool, error) {
	if !openCodeControlAPIConfigured(cfg) || planID == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	c, err := cfg.apiClient()
	if err != nil {
		cancel()
		return true, err
	}
	accounts, err := c.ListOpenCodeAccounts(ctx)
	cancel()
	if err != nil {
		if openCodeServiceUnavailable(err) {
			return false, nil
		}
		return true, fmt.Errorf("list OpenCode accounts: %w", err)
	}
	providerID := ""
	found := false
	for _, a := range accounts {
		if a.PlanID == planID {
			providerID = a.ProviderID
			found = true
			break
		}
	}
	if !found {
		return false, nil
	}
	if providerID == "" {
		providerID = planID
	}
	logoutCtx, cancelLogout := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelLogout()
	if err := c.LogoutOpenCodeAuth(logoutCtx, providerID, wireapi.OpenCodeAuthLogoutRequest{PlanID: planID}); err != nil {
		return true, err
	}
	return true, nil
}
