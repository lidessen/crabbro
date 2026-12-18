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
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/siwc"
)

var gatewayAuthRequest = doRequest

const gatewayAuthUsage = "usage: crabbro gateway auth <providers|login|status|logout>"
const gatewayAuthLoginUsage = "login [provider-or-plan] [--method <oauth|api-key>] [--plan <plan-id>] [--stdin] [--no-browser]"
const gatewayAuthLoginFullUsage = "usage: crabbro gateway auth " + gatewayAuthLoginUsage
const gatewayAuthSessionSaved = "Gateway authentication session saved."

func gatewayAuth(cfg *clientConfig, args []string) error {
	if len(args) == 0 {
		return errors.New(gatewayAuthUsage)
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Println(gatewayAuthUsage + "\n  providers [--pretty]\n  " + gatewayAuthLoginUsage + "\n  status [--pretty]\n  logout <plan-id>")
		return nil
	case "providers":
		return gatewayAuthProvidersFor(cfg, args[1:], os.Stdout)
	case "status":
		return gatewaySIWCStatus(cfg, args[1:])
	case "login":
		fs := flag.NewFlagSet("gateway auth login", flag.ContinueOnError)
		noBrowser := fs.Bool("no-browser", false, "Print the URL without opening a browser")
		method := fs.String("method", "", "Authentication method")
		planID := fs.String("plan", "", "Plan ID for a provider")
		stdin := fs.Bool("stdin", false, "Read API key from standard input")
		fs.SetOutput(io.Discard)
		// The public syntax permits flags on either side of the plan ID.
		loginArgs := args[1:]
		if len(loginArgs) > 0 && len(loginArgs[0]) > 0 && loginArgs[0][0] != '-' {
			loginArgs = append(append([]string{}, loginArgs[1:]...), loginArgs[0])
		}
		if err := fs.Parse(loginArgs); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Println(gatewayAuthLoginFullUsage)
				return nil
			}
			return errors.New("invalid gateway auth login options")
		}
		if fs.NArg() > 1 || (fs.NArg() == 1 && fs.Arg(0) == "") {
			return errors.New(gatewayAuthLoginFullUsage)
		}
		var planSet, methodSet bool
		fs.Visit(func(f *flag.Flag) {
			planSet = planSet || f.Name == "plan"
			methodSet = methodSet || f.Name == "method"
		})
		if planSet && *planID == "" {
			return errors.New("invalid gateway plan ID")
		}
		authKind := provider.AuthKind(*method)
		if authKind != "" || (fs.NArg() == 0 && methodSet) {
			if err := validateGatewayAuthMethod(authKind); err != nil {
				return err
			}
		}
		interactive := !*stdin && tuiIsTerminal(os.Stdin) && tuiIsTerminal(os.Stdout)
		signals := []os.Signal{os.Interrupt}
		if interactive {
			signals = tuiPromptSignals()
		}
		ctx, stop := signal.NotifyContext(context.Background(), signals...)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		return gatewayAuthProvision(ctx, cfg, fs.Arg(0), *planID, authKind, *stdin, os.Stdin, os.Stdout, func(store siwc.Store, refs gatewaySIWCStatusEntry) error {
			return gatewayAuthLogin(ctx, siwc.Client{}, store, refs, os.Stdout, interactive, !*noBrowser, openGatewayAuthBrowser, net.Listen)
		})
	case "logout":
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			fmt.Println("usage: crabbro gateway auth logout <plan-id>")
			return nil
		}
		if len(args) != 2 || args[1] == "" || args[1][0] == '-' {
			return errors.New("usage: crabbro gateway auth logout <plan-id>")
		}
		refs, err := gatewayAuthPlan(cfg, args[1])
		if err != nil {
			return err
		}
		if err := gatewayAuthLogout(gatewayAuthStore(), refs); err != nil {
			return err
		}
		fmt.Println("Gateway authentication session removed; host ID preserved.")
		return nil
	default:
		return errors.New(gatewayAuthUsage)
	}
}

func gatewayAuthProviders(args []string, out io.Writer) error {
	return gatewayAuthProvidersFor(nil, args, out)
}

func gatewayAuthProvidersFor(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway auth providers", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, "usage: crabbro gateway auth providers [--pretty]")
		return err
	} else if err != nil || fs.NArg() != 0 {
		return errors.New("usage: crabbro gateway auth providers [--pretty]")
	}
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
	if *pretty {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(list)
}

func gatewayProvidersCmd(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway providers", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, "usage: crabbro gateway providers [--pretty]")
		return err
	} else if err != nil || fs.NArg() != 0 {
		return errors.New("usage: crabbro gateway providers [--pretty]")
	}
	providers, _ := resolveCLIProviders(cfg)
	if !*pretty {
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

func resolveCLIProviders(cfg *clientConfig) ([]shared.GatewayProviderStatus, *provider.Registry) {
	reg := offlineCLIProviderRegistry(cfg != nil)
	if cfg != nil && (cfg.UDS != "" || cfg.TCP != "") {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		items, err := cfg.apiClient().ListGatewayProviders(ctx)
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

func gatewayAuthLogin(ctx context.Context, client siwc.Client, store siwc.Store, refs gatewaySIWCStatusEntry, out io.Writer, animate, launch bool, openBrowser func(context.Context, string) error, listen func(string, string) (net.Listener, error)) error {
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
	stopWaiting := tuiSpinner(ctx, out, animate, "Waiting for browser authorization...")
	defer stopWaiting()
	select {
	case <-ctx.Done():
		return errors.New("gateway authentication canceled or timed out")
	case <-serveErr:
		return errors.New("authentication callback listener stopped")
	case result := <-callbacks:
		stopWaiting()
		tokens, err := client.Exchange(ctx, d, attempt, result.callback)
		if err != nil || tokens.IDToken == "" || !tokens.GrantedDirect() {
			return errors.New("gateway authentication exchange or verification failed")
		}
		if err := store.Save(refs.SessionRef, tokens); err != nil {
			return errors.New("save gateway authentication session failed")
		}
		return nil
	}
}
