// Command crabbrod is the proxy daemon. It starts an HTTP forward proxy
// with request/response capture and exposes a local control API for querying
// status, listing captured requests, and subscribing to live events.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"crypto/rand"
	"encoding/hex"
	"path/filepath"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/decision"
	"github.com/lidessen/crabbro/internal/fixture"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
	"github.com/lidessen/crabbro/internal/history"
	"github.com/lidessen/crabbro/internal/inspect"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/opencodeprovider"
	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/proxy"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	if err := rejectPlaintextGatewayTokenArgs(os.Args[1:]); err != nil {
		return err
	}
	// CLI flags.
	proxyAddr := flag.String("proxy-addr", shared.DefaultProxyAddr, "Address for the HTTP proxy to listen on")
	udsPath := flag.String("uds-path", shared.DefaultUDSPathForHome(), "Unix domain socket path for the control API")
	tcpAddr := flag.String("tcp-addr", shared.DefaultTCPAddr, "TCP address for the control API")
	ringSize := flag.Int("ring-buffer-size", shared.DefaultRingBufferCapacity, "Number of requests to keep in the ring buffer")
	fixtureDir := flag.String("fixture-dir", "", "Directory for fixture storage (default $CRABBRO_HOME/fixtures; default ~/.crabbro/fixtures/)")

	// MITM flags (Milestone 3).
	mitmEnabled := flag.Bool("mitm", false, "Enable HTTPS MITM interception on startup")
	mitmAllow := flag.String("mitm-allow", "", "Comma-separated list of allowed domain patterns for MITM")
	mitmDeny := flag.String("mitm-deny", "", "Comma-separated list of denied domain patterns for MITM")
	historyPath := flag.String("history", "", "SQLite history path (default: history.db next to the socket; 'off' disables)")
	historyRetention := flag.Duration("history-retention", shared.DefaultHistoryRetention, "How long to keep captured exchanges")
	historyMax := flag.Int("history-max-rows", shared.DefaultHistoryMaxRows, "Maximum stored exchanges")
	gatewayAddr := flag.String("gateway-addr", shared.DefaultGatewayAddr, "Listen address for the multi-protocol LLM/Decision gateway ('off' disables)")
	gatewayTokenFile := flag.String("gateway-token-file", "", "Path to a mode-0600 file containing the gateway bearer/API token (default: CRABBRO_GATEWAY_TOKEN or $CRABBRO_HOME/gateway.token)")
	gatewayTrustedProxies := flag.String("gateway-trusted-proxies", "", "Comma-separated trusted proxy IPs/CIDRs for gateway client IP extraction")
	gatewayNoAuthCIDRs := flag.String("gateway-no-auth-cidrs", "", "Comma-separated client IPs/CIDRs allowed tokenless gateway access")
	gatewayCapture := flag.String("gateway-capture", "preview", "Gateway exchange capture mode: preview, metadata-only, or off")
	gatewayMaxBody := flag.Int64("gateway-max-request-body", shared.DefaultMaxGatewayRequestBody, "Maximum gateway request body size in bytes")
	gatewayUsageRetention := flag.Duration("gateway-usage-retention", shared.DefaultGatewayUsageRetention, "How long to retain gateway usage records")
	flag.Parse()

	homeDir := shared.HomeDir()
	udsDir := filepath.Dir(expandDaemonPath(*udsPath))
	defer setupDaemonLog(udsDir, os.Stderr)()
	startup, err := resolveDaemonStartup(flag.CommandLine, homeDir, daemonFlagValues{
		proxyAddr:             *proxyAddr,
		tcpAddr:               *tcpAddr,
		ringSize:              *ringSize,
		historyPath:           *historyPath,
		historyRetention:      *historyRetention,
		historyMaxRows:        *historyMax,
		mitmEnabled:           *mitmEnabled,
		mitmAllow:             *mitmAllow,
		mitmDeny:              *mitmDeny,
		gatewayAddr:           *gatewayAddr,
		gatewayTokenFile:      *gatewayTokenFile,
		gatewayTrustedProxies: *gatewayTrustedProxies,
		gatewayNoAuthCIDRs:    *gatewayNoAuthCIDRs,
		gatewayCapture:        *gatewayCapture,
		gatewayMaxBody:        *gatewayMaxBody,
		gatewayUsageRetention: *gatewayUsageRetention,
	})
	if err != nil {
		return err
	}
	cfgVals := startup.Resolved.Values

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	log.Printf("crabbrod starting (version %s)", version.String())
	log.Printf("proxy address:  %s", cfgVals.ProxyAddr)
	log.Printf("control API:    UDS=%s, TCP=%s", *udsPath, cfgVals.APITCPAddr)
	log.Printf("ring buffer:    %d entries", cfgVals.RingBufferSize)

	// Create shared components.
	rb := ring.NewRequestBuffer(cfgVals.RingBufferSize)
	ruleStore := rule.NewRuleStore()
	ruleEngine := rule.NewRuleEngine()
	secretStore := secret.New(filepath.Join(homeDir, "secrets"))
	rulesDir := rule.OpenDir(filepath.Join(homeDir, "rules"))
	if diags, complete := rulesDir.Sync(ruleStore); !complete {
		log.Printf("rules: %d file diagnostics", len(diags))
	}
	pluginMgr, err := plugin.NewManager(filepath.Join(homeDir, "plugins"), secretStore)
	if err != nil {
		log.Printf("plugins: %v", err)
	} else {
		ruleEngine.Runtime = pluginMgr
		defer pluginMgr.Close()
	}

	// -----------------------------------------------------------------------
	// MITM initialization (Milestone 3)
	// -----------------------------------------------------------------------
	mitmHandler, err := prepareMITM(homeDir)
	if err != nil {
		if cfgVals.MITMEnabled || len(cfgVals.MITMAllow) > 0 || len(cfgVals.MITMDeny) > 0 {
			return err
		}
		log.Printf("MITM unavailable: %v", err)
	} else {
		mitmHandler.SetEnabled(cfgVals.MITMEnabled)
		mitmHandler.Matcher.SetAllow(cfgVals.MITMAllow)
		mitmHandler.Matcher.SetDeny(cfgVals.MITMDeny)
		log.Printf("MITM: enabled=%t, allow=%q, deny=%q",
			cfgVals.MITMEnabled, mitmHandler.Matcher.AllowPatterns(), mitmHandler.Matcher.DenyPatterns())
	}

	// Shared exchange observation sink.
	bodyCache := capture.NewBodyCache(shared.MaxBodyCacheBytes, shared.MaxBodySize)
	eventHub := capture.NewEventHub()
	sessions := session.New(1024)
	sessions.SetObserver(func(a shared.Activity) {
		eventHub.Emit(&shared.Event{
			Type:      shared.EventActivity,
			RequestID: shared.RequestID(a.RequestID),
			Timestamp: a.At,
			Payload:   a,
		})
	})
	sink := capture.NewDefaultSink(rb, bodyCache, eventHub, sessions, nil)

	// Start proxy.
	pxy := proxy.NewWithSink(cfgVals.ProxyAddr, sink, ruleStore, ruleEngine)

	// Wire MITM to proxy (if configured) and publish one policy snapshot.
	// An empty allowlist denies interception.
	if mitmHandler != nil {
		pxy.MITMHandler = mitmHandler
	}
	if mitmHandler != nil {
		pxy.PublishFromMITM()
	} else {
		pxy.PublishPolicy(proxy.NetworkPolicy{Enabled: false, EmptyAllowDenies: true})
	}
	if mitmHandler != nil && cfgVals.MITMEnabled && len(mitmHandler.Matcher.AllowPatterns()) == 0 {
		log.Printf("MITM: enabled with an empty allowlist; no host will be intercepted until a pattern is added")
	}

	// Create stores.
	if strings.TrimSpace(*fixtureDir) == "" {
		*fixtureDir = filepath.Join(homeDir, "fixtures")
	}
	fixtureStore, err := fixture.New(*fixtureDir)
	if err != nil {
		pxy.Stop()
		return fmt.Errorf("creating fixture store: %w", err)
	}
	log.Printf("fixture store:  %s", fixtureStore.BaseDir())

	// Use the rule store for the RuleCountFn.
	ruleCountFn := ruleStore.Count

	// Start control API.
	apiSrv := api.New(*udsPath, cfgVals.APITCPAddr, rb, bodyCache, eventHub, fixtureStore, ruleStore, ruleEngine, cfgVals.ProxyAddr, mitmHandler)
	apiSrv.Version = version.String()
	apiSrv.RequestCountFn = pxy.RequestCount
	apiSrv.RuleCountFn = ruleCountFn
	apiSrv.Sessions = sessions
	apiSrv.Secrets = secretStore
	apiSrv.PublishMITM = func() { pxy.PublishFromMITM() }
	apiSrv.Replay = func(req shared.VerifyRequest) (shared.VerifyResult, error) {
		return pxy.Replay(string(req.RequestID), req.ExpectStatus, req.ExpectBodyContains)
	}
	apiSrv.RulesDir = rulesDir
	inspectRT := inspect.NewRuntime(filepath.Join(homeDir, "scope"))
	inspectRT.Scopes = sessions
	pxy.Inspect = inspectRT
	apiSrv.Inspect = inspectRT
	providerRegistry := provider.NewRegistry()
	apiSrv.Providers = providerRegistry
	if pluginMgr != nil {
		apiSrv.Plugins = pluginMgr
	}
	if histPath := startup.HistoryPath; histPath != "" {
		hist, err := history.Open(histPath, cfgVals.HistoryRetention, cfgVals.HistoryMaxRows)
		if err != nil {
			log.Printf("history: %v", err)
		} else {
			sink.History = hist
			apiSrv.History = hist
			log.Printf("history: %s (retention %s, max %d)", histPath, cfgVals.HistoryRetention.String(), cfgVals.HistoryMaxRows)
			defer hist.Close()
		}
	}
	tokenPath := filepath.Join(filepath.Dir(expandDaemonPath(*udsPath)), "api.token")
	token, err := loadOrCreateToken(tokenPath)
	if err != nil {
		return fmt.Errorf("control API token: %w", err)
	}
	apiSrv.Token = token
	log.Printf("control API token: %s", tokenPath)

	bridge := &offloadBridge{}
	pxy.GatewayOffloader = bridge
	gatewayRoot := filepath.Join(homeDir, "gateway")
	gwCtrl := &gatewayController{addr: cfgVals.GatewayListenAddr, bridge: bridge, api: apiSrv, providers: providerRegistry,
		options: gateway.Options{
			Token:          startup.GatewayToken,
			TrustedProxies: cfgVals.GatewayTrustedProxies,
			NoAuthCIDRs:    cfgVals.GatewayNoAuthCIDRs,
			CaptureMode:    cfgVals.GatewayCaptureMode,
			MaxRequestBody: cfgVals.GatewayMaxRequestBody,
			UsageRetention: cfgVals.GatewayUsageRetention,
			RootDir:        gatewayRoot,
		},
		secrets: secretStore, sink: sink, rules: ruleStore,
	}
	settingsCtrl := &settingsController{
		homeDir:       homeDir,
		flagOverrides: startup.FlagOverrides,
		mitmHandler:   mitmHandler,
		publishMITM:   func() { pxy.PublishFromMITM() },
		eventHub:      eventHub,
		gwCtrl:        gwCtrl,
	}
	gwCtrl.persistListener = settingsCtrl.PersistGatewayListener
	apiSrv.GetSettings = settingsCtrl.Get
	apiSrv.PatchSettings = settingsCtrl.Patch
	apiSrv.PersistMITM = settingsCtrl.PersistMITM
	if pluginMgr != nil {
		if err := pluginMgr.BindProviderRegistry(providerRegistry, gwCtrl.reloadGateway); err != nil {
			log.Printf("plugin providers: %v", err)
		}
	}
	opencodeMgr, err := opencodeprovider.NewManager(filepath.Join(homeDir, "opencode-providers"), secretStore)
	if err != nil {
		log.Printf("opencode providers: %v", err)
	} else {
		defer opencodeMgr.Close()
		if err := opencodeMgr.BindProviderRegistry(providerRegistry, gwCtrl.reloadGateway); err != nil {
			log.Printf("opencode providers: %v", err)
		}
		apiSrv.OpenCode = newOpenCodeServiceAdapter(
			opencodeMgr,
			secretStore,
			gwCtrl.options.RootDir,
			providerRegistry,
			gwCtrl.reloadGateway,
		)
	}
	apiSrv.StartGateway = gwCtrl.Start
	apiSrv.StopGateway = gwCtrl.Stop
	if gwCtrl.addr != "" && !strings.EqualFold(gwCtrl.addr, "off") && !strings.EqualFold(gwCtrl.addr, "disabled") {
		if _, err := gwCtrl.Start(context.Background(), api.GatewayStartRequest{}); err != nil {
			pxy.Stop()
			return fmt.Errorf("starting gateway: %w", err)
		}
		gw := bridge.ptr.Load()
		decClient := decision.New(bridge, "decision")
		apiSrv.Decision = decClient
		if pluginMgr != nil {
			pluginMgr.Decision = decClient
			st := decClient.Status()
			if err := decision.WriteSink(filepath.Join(homeDir, "decision-sink.json"), decision.Sink{Instance: "local", Principal: "crabbrod", Endpoint: "gateway://route/decision", Model: st.Model, Provider: st.Provider}); err != nil {
				log.Printf("decision sink: %v", err)
			}
		}
		log.Printf("gateway addr:   %s (capture=%s)", gw.Addr(), cfgVals.GatewayCaptureMode)
	} else {
		log.Printf("gateway:        disabled")
	}

	if err := pxy.Start(); err != nil {
		_, _ = gwCtrl.Stop(context.Background())
		return fmt.Errorf("starting proxy: %w", err)
	}
	log.Printf("proxy listening on %s", pxy.Addr())
	apiSrv.ProxyAddr = pxy.Addr()

	if err := apiSrv.Start(); err != nil {
		_, _ = gwCtrl.Stop(context.Background())
		pxy.Stop()
		return fmt.Errorf("starting control API: %w", err)
	}

	log.Printf("crabbrod is ready")

	// Wait for shutdown signal.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("received signal %v, shutting down", sig)

	// Graceful shutdown runs independent services concurrently.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		if _, err := gwCtrl.Stop(ctx); err != nil {
			log.Printf("gateway shutdown error: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := pxy.Stop(); err != nil {
			log.Printf("proxy shutdown error: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := apiSrv.Stop(ctx); err != nil {
			log.Printf("API server shutdown error: %v", err)
		}
	}()
	wg.Wait()
	if *udsPath != "" {
		_ = os.Remove(expandDaemonPath(*udsPath))
	}

	log.Printf("crabbrod stopped")

	return nil
}

func resolveHistoryPath(flagPath, uds string) string {
	switch strings.ToLower(strings.TrimSpace(flagPath)) {
	case "off", "none", "disabled":
		return ""
	}
	if flagPath != "" {
		return flagPath
	}
	return filepath.Join(filepath.Dir(expandDaemonPath(uds)), "history.db")
}

func expandDaemonPath(path string) string {
	if len(path) > 1 && path[0] == '~' {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}

func loadOrCreateToken(path string) (string, error) {
	tok, err := shared.ReadCredentialFile(path, "api token file", shared.DefaultMaxCredentialFileBytes)
	if err == nil {
		if tok != "" {
			return tok, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok = hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	if err := shared.WriteFileAtomic(path, []byte(tok+"\n"), 0600); err != nil {
		return "", err
	}
	return tok, nil
}

func prepareMITM(homeDir string) (*mitm.MITMHandler, error) {
	certDir := filepath.Join(homeDir, "certs")
	ca, err := mitm.LoadPEM(filepath.Join(certDir, mitm.DefaultCertFile), filepath.Join(certDir, mitm.DefaultKeyFile))
	if err == nil {
		log.Printf("MITM: root CA loaded from %s", certDir)
		return mitm.NewMITMHandler(ca, 1024), nil
	}

	log.Printf("MITM: no existing CA found (%v), generating a new one", err)
	ca, err = mitm.GenerateCA()
	if err != nil {
		return nil, fmt.Errorf("generating root CA: %w", err)
	}
	if err := mitm.SavePEM(ca, filepath.Join(certDir, mitm.DefaultCertFile), filepath.Join(certDir, mitm.DefaultKeyFile)); err != nil {
		return nil, fmt.Errorf("saving root CA: %w", err)
	}
	log.Printf("MITM: root CA generated and saved to %s", certDir)
	return mitm.NewMITMHandler(ca, 1024), nil
}

// offloadBridge keeps the proxy's offload target safe across gateway restarts.
type offloadBridge struct {
	ptr atomic.Pointer[gateway.Gateway]
}

func (b *offloadBridge) Offload(req *http.Request) (*http.Response, error) {
	gw := b.ptr.Load()
	if gw == nil {
		return nil, fmt.Errorf("gateway unavailable")
	}
	return gw.Offload(req)
}
func (b *offloadBridge) MaxRequestBody() int64 {
	if gw := b.ptr.Load(); gw != nil {
		return gw.MaxRequestBody()
	}
	return shared.DefaultMaxGatewayRequestBody
}
func (b *offloadBridge) InvokeDecision(ctx context.Context, routeID string, req *ir.DecisionRequest) (*ir.DecisionResponse, error) {
	gw := b.ptr.Load()
	if gw == nil {
		return nil, fmt.Errorf("gateway unavailable")
	}
	return gw.InvokeDecision(ctx, routeID, req)
}
func (b *offloadBridge) DecisionStatus(routeID string) (bool, string, string, string) {
	if gw := b.ptr.Load(); gw != nil {
		return gw.DecisionStatus(routeID)
	}
	return false, "", "", ""
}

type gatewayController struct {
	rules           *rule.RuleStore
	mu              sync.Mutex
	addr            string
	gw              *gateway.Gateway
	bridge          *offloadBridge
	api             *api.Server
	providers       *provider.Registry
	options         gateway.Options
	secrets         *secret.Store
	sink            capture.ExchangeSink
	persistListener func(listenAddr string, trustedProxies []string) error
	reloadPending   atomic.Bool
}

func (c *gatewayController) reloadGateway() {
	if c == nil {
		return
	}
	c.reloadPending.Store(true)
	if gw := c.bridge.ptr.Load(); gw != nil {
		c.reloadPending.Store(false)
		gw.Reload()
	}
}

// splitGatewayList parses a comma-separated CLI list of IPs/CIDRs.
func splitGatewayList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *gatewayController) Start(ctx context.Context, req api.GatewayStartRequest) (shared.GatewayStatusResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return shared.GatewayStatusResponse{}, err
	}
	if c.gw != nil && !req.Restart {
		return shared.GatewayStatusResponse{}, api.ErrGatewayRunning
	}
	addr := strings.TrimSpace(req.ListenAddr)
	if addr == "" {
		addr = c.addr
	}
	if addr == "" || strings.EqualFold(addr, "off") || strings.EqualFold(addr, "disabled") {
		addr = shared.DefaultGatewayAddr
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return shared.GatewayStatusResponse{}, fmt.Errorf("%w: %v", api.ErrInvalidGatewayAddress, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return shared.GatewayStatusResponse{}, fmt.Errorf("%w: invalid port %q", api.ErrInvalidGatewayAddress, port)
	}
	switch c.options.CaptureMode {
	case "preview", "metadata-only", "off":
	default:
		return shared.GatewayStatusResponse{}, fmt.Errorf("invalid gateway capture mode %q", c.options.CaptureMode)
	}
	trustedProxies := c.options.TrustedProxies
	if req.TrustedProxies != nil {
		trustedProxies = req.TrustedProxies
	}
	if _, err := reqattr.ParseTrustedProxies(trustedProxies); err != nil {
		return shared.GatewayStatusResponse{}, fmt.Errorf("invalid gateway trusted_proxies: %w", err)
	}

	prevGW := c.gw
	prevAddr := c.addr
	prevTrusted := c.options.TrustedProxies
	if prevGW != nil {
		c.gw = nil
		c.bridge.ptr.Store(nil)
		c.api.SetGateway(nil)
		_ = prevGW.Stop()
	}

	startWith := func(listenAddr string, proxies []string) (*gateway.Gateway, error) {
		opts := c.options
		opts.ListenAddr = listenAddr
		opts.TrustedProxies = proxies
		opts.Providers = c.providers
		opts.OnConfigChange = c.syncOffloadRules
		opts.DeferInitialConfigChange = true
		gw, err := gateway.New(opts, c.secrets, c.sink)
		if err != nil {
			return nil, err
		}
		if err := gw.Start(); err != nil {
			_ = gw.Stop()
			return nil, err
		}
		return gw, nil
	}

	gw, err := startWith(addr, trustedProxies)
	if err != nil {
		if prevGW != nil {
			// Roll back so a failed hot-restart never leaves the gateway down.
			if restored, rErr := startWith(prevAddr, prevTrusted); rErr == nil {
				c.gw = restored
				c.addr = prevAddr
				c.options.TrustedProxies = prevTrusted
				c.bridge.ptr.Store(restored)
				c.api.SetGateway(restored)
				c.syncOffloadRulesFor(restored, restored.Config.Snapshot())
			}
		}
		return shared.GatewayStatusResponse{}, err
	}

	c.gw = gw
	c.addr = addr
	c.options.TrustedProxies = append([]string(nil), trustedProxies...)
	c.bridge.ptr.Store(gw)
	c.api.SetGateway(gw)
	c.syncOffloadRulesFor(gw, gw.Config.Snapshot())
	if c.reloadPending.Swap(false) {
		gw.Reload()
	}
	if req.Persist {
		if c.persistListener != nil {
			if err := c.persistListener(addr, c.options.TrustedProxies); err != nil {
				return gw.Status(), fmt.Errorf("gateway started on %s, but saving config.yaml failed: %w", gw.Addr(), err)
			}
		} else {
			if err := config.SaveServerConfig(c.options.RootDir, config.ServerConfig{
				ListenAddr:     addr,
				TrustedProxies: c.options.TrustedProxies,
			}); err != nil {
				return gw.Status(), fmt.Errorf("gateway started on %s, but saving %s failed: %w", gw.Addr(), config.ServerConfigFile, err)
			}
		}
	}
	return gw.Status(), nil
}

// ApplySettings applies gateway-reload scalar settings atomically with rollback.
// If listenAddr is "off"/"disabled", the running gateway is stopped cleanly.
func (c *gatewayController) ApplySettings(ctx context.Context, listenAddr string, trustedProxies, noAuthCIDRs []string, captureMode string, maxBody int64, listenTouched bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if isGatewayDisabledAddr(listenAddr) {
		c.addr = listenAddr
		c.options.TrustedProxies = append([]string(nil), trustedProxies...)
		c.options.NoAuthCIDRs = append([]string(nil), noAuthCIDRs...)
		c.options.CaptureMode = captureMode
		c.options.MaxRequestBody = maxBody
		if c.gw != nil {
			gw := c.gw
			c.gw = nil
			c.bridge.ptr.Store(nil)
			c.api.SetGateway(nil)
			err := gw.Stop()
			if c.rules != nil {
				_ = c.rules.SyncManagedRules("gateway-plan", nil)
			}
			return err
		}
		return nil
	}

	// If gateway is currently stopped and the user only adjusted options other than
	// listen_addr, update stored options without starting the listener.
	if c.gw == nil && !listenTouched {
		c.addr = listenAddr
		c.options.TrustedProxies = append([]string(nil), trustedProxies...)
		c.options.NoAuthCIDRs = append([]string(nil), noAuthCIDRs...)
		c.options.CaptureMode = captureMode
		c.options.MaxRequestBody = maxBody
		return nil
	}

	prevGW := c.gw
	prevAddr := c.addr
	prevOpts := c.options

	if prevGW != nil {
		c.gw = nil
		c.bridge.ptr.Store(nil)
		c.api.SetGateway(nil)
		_ = prevGW.Stop()
	}

	startWith := func(addr string, base gateway.Options) (*gateway.Gateway, error) {
		opts := base
		opts.ListenAddr = addr
		opts.Providers = c.providers
		opts.OnConfigChange = c.syncOffloadRules
		opts.DeferInitialConfigChange = true
		gw, err := gateway.New(opts, c.secrets, c.sink)
		if err != nil {
			return nil, err
		}
		if err := gw.Start(); err != nil {
			_ = gw.Stop()
			return nil, err
		}
		return gw, nil
	}

	nextOpts := c.options
	nextOpts.TrustedProxies = append([]string(nil), trustedProxies...)
	nextOpts.NoAuthCIDRs = append([]string(nil), noAuthCIDRs...)
	nextOpts.CaptureMode = captureMode
	nextOpts.MaxRequestBody = maxBody

	gw, err := startWith(listenAddr, nextOpts)
	if err != nil {
		if prevGW != nil {
			if restored, rErr := startWith(prevAddr, prevOpts); rErr == nil {
				c.gw = restored
				c.addr = prevAddr
				c.options = prevOpts
				c.bridge.ptr.Store(restored)
				c.api.SetGateway(restored)
				c.syncOffloadRulesFor(restored, restored.Config.Snapshot())
			}
		}
		return err
	}

	c.gw = gw
	c.addr = listenAddr
	c.options = nextOpts
	c.bridge.ptr.Store(gw)
	c.api.SetGateway(gw)
	c.syncOffloadRulesFor(gw, gw.Config.Snapshot())
	if c.reloadPending.Swap(false) {
		gw.Reload()
	}
	return nil
}
func (c *gatewayController) Stop(ctx context.Context) (shared.GatewayStatusResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gw == nil {
		return shared.GatewayStatusResponse{Enabled: false}, nil
	}
	gw := c.gw
	c.gw = nil
	c.bridge.ptr.Store(nil)
	c.api.SetGateway(nil)
	err := gw.Stop()
	if c.rules != nil {
		if syncErr := c.rules.SyncManagedRules("gateway-plan", nil); syncErr != nil {
			return shared.GatewayStatusResponse{Enabled: false}, syncErr
		}
	}
	return shared.GatewayStatusResponse{Enabled: false}, err
}

func (c *gatewayController) syncOffloadRules(snap *config.Snapshot) {
	c.syncOffloadRulesFor(c.bridge.ptr.Load(), snap)
}

func (c *gatewayController) syncOffloadRulesFor(gw *gateway.Gateway, snap *config.Snapshot) {
	if c.rules == nil {
		return
	}
	rules, err := config.BuildManagedOffloadRules(snap)
	if err == nil {
		err = c.rules.SyncManagedRules("gateway-plan", rules)
	}
	if gw != nil {
		gw.SetOffloadSyncError(err)
	}
	if err != nil {
		log.Printf("sync gateway plan offload rules: %v", err)
	}
}
