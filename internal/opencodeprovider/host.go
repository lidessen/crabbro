package opencodeprovider

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lidessen/crabbro/internal/secret"
)

//go:embed js/host.mjs
var hostScript []byte

const (
	hostStartupTimeout = 20 * time.Second
	hostStopTimeout    = 3 * time.Second
)

type accountOwner struct {
	PackageID  string
	ProviderID string
	PlanID     string
}

type accountBinding struct {
	PackageID     string
	ProviderID    string
	PlanID        string
	CredentialRef string
}

func (b accountBinding) owner() accountOwner {
	return accountOwner{
		PackageID:  b.PackageID,
		ProviderID: b.ProviderID,
		PlanID:     b.PlanID,
	}
}

type bunHost struct {
	ensureBun     BunEnsurer
	secrets       *secret.Store
	onAuthPersist func(providerID, credRef string)

	mu               sync.Mutex
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	exited           bool
	waitCh           chan struct{}
	runtimeDir       string
	runtimeLink      string
	sockPath         string
	hostToken        string
	callbackSockPath string
	callbackToken    string
	callbackSrv      *http.Server
	callbackLn       net.Listener
	client           *http.Client
	transport        *http.Transport
	closed           bool
	killFast         bool

	bindMu     sync.Mutex
	bindings   map[string]accountBinding
	credOwners map[string]accountOwner

	credMuLock sync.Mutex
	credLocks  map[string]*sync.Mutex
}

func newBunHost(ensure BunEnsurer, secrets *secret.Store, onAuthPersist func(providerID, credRef string)) *bunHost {
	return &bunHost{
		ensureBun:     ensure,
		secrets:       secrets,
		onAuthPersist: onAuthPersist,
		bindings:      make(map[string]accountBinding),
		credOwners:    make(map[string]accountOwner),
		credLocks:     make(map[string]*sync.Mutex),
	}
}

func (h *bunHost) credLock(credRef string) *sync.Mutex {
	h.credMuLock.Lock()
	defer h.credMuLock.Unlock()
	mu, ok := h.credLocks[credRef]
	if !ok {
		mu = &sync.Mutex{}
		h.credLocks[credRef] = mu
	}
	return mu
}

func randomToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (h *bunHost) bindAccount(handle string, binding accountBinding) error {
	if handle == "" {
		return nil
	}
	h.bindMu.Lock()
	defer h.bindMu.Unlock()
	owner := binding.owner()
	if existing, ok := h.credOwners[binding.CredentialRef]; ok && existing != owner {
		return fmt.Errorf("%w: credential is already bound to another account", ErrConflict)
	}
	h.bindings[handle] = binding
	if binding.CredentialRef != "" {
		h.credOwners[binding.CredentialRef] = owner
	}
	return nil
}

func (h *bunHost) unbindAccount(handle string) {
	if handle == "" {
		return
	}
	h.bindMu.Lock()
	binding, ok := h.bindings[handle]
	delete(h.bindings, handle)
	if ok && binding.CredentialRef != "" {
		stillUsed := false
		for _, b := range h.bindings {
			if b.CredentialRef == binding.CredentialRef {
				stillUsed = true
				break
			}
		}
		if !stillUsed {
			delete(h.credOwners, binding.CredentialRef)
		}
	}
	h.bindMu.Unlock()
}

func (h *bunHost) lookupBinding(handle string) (accountBinding, bool) {
	h.bindMu.Lock()
	defer h.bindMu.Unlock()
	b, ok := h.bindings[handle]
	return b, ok
}

// killNow immediately terminates the Bun subprocess with SIGKILL so any
// loopback listeners owned by an ephemeral login flow close at the OS level
// before returning.
func (h *bunHost) killNow() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.killFast = true
	if h.closed {
		return nil
	}
	h.closed = true
	h.stopLocked()
	return nil
}

// Close stops the Bun host and removes all private runtime state.
func (h *bunHost) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	h.stopLocked()
	return nil
}

func (h *bunHost) procAliveLocked() bool {
	if h.cmd == nil || h.exited {
		return false
	}
	if h.waitCh != nil {
		select {
		case <-h.waitCh:
			return false
		default:
		}
	}
	return true
}

func (h *bunHost) ensureStarted(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("opencode host is closed")
	}
	if h.procAliveLocked() && h.client != nil {
		return nil
	}
	return h.startLocked(ctx)
}

func (h *bunHost) startLocked(ctx context.Context) error {
	if h.closed {
		return errors.New("opencode host is closed")
	}
	// Clean up any dead process or partial state from a previous attempt.
	h.stopLocked()
	startCtx, cancel := context.WithTimeout(ctx, hostStartupTimeout)
	defer cancel()
	bunPath, err := h.ensureBun(startCtx)
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	layout, err := createHostRuntime(cwd)
	if err != nil {
		return err
	}
	runtimeDir := layout.dir
	cleanupDir := func() { layout.cleanup() }
	_ = os.Chmod(runtimeDir, 0o700)
	homeDir := filepath.Join(runtimeDir, "home")
	configDir := filepath.Join(runtimeDir, "config")
	dataDir := filepath.Join(runtimeDir, "data")
	cacheDir := filepath.Join(runtimeDir, "cache")
	tmpDir := filepath.Join(runtimeDir, "tmp")
	if layout.bunDir == "" {
		layout.bunDir = homeDir
	}
	for _, d := range []string{homeDir, configDir, dataDir, cacheDir, tmpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			cleanupDir()
			return fmt.Errorf("create opencode host sandbox dir")
		}
	}
	scriptPath := filepath.Join(runtimeDir, "host.mjs")
	if err := os.WriteFile(scriptPath, hostScript, 0o600); err != nil {
		cleanupDir()
		return fmt.Errorf("write opencode host script")
	}
	hostToken, err := randomToken()
	if err != nil {
		cleanupDir()
		return fmt.Errorf("generate opencode host token")
	}
	callbackToken, err := randomToken()
	if err != nil {
		cleanupDir()
		return fmt.Errorf("generate opencode callback token")
	}
	callbackSockAbs := filepath.Join(runtimeDir, "callback.sock")
	hostSock := layout.hostSock
	callbackSock := layout.callbackSock
	bunDir := layout.bunDir

	// Start the private callback server before spawning Bun so callbacks can
	// never race the listener.
	ln, err := net.Listen("unix", callbackSock)
	if err != nil {
		cleanupDir()
		return fmt.Errorf("listen opencode callback socket: %w", err)
	}
	_ = os.Chmod(callbackSockAbs, 0o600)
	mux := http.NewServeMux()
	mux.HandleFunc("/internal/auth/get", h.handleAuthGet)
	mux.HandleFunc("/internal/auth/set", h.handleAuthSet)
	cbServer := &http.Server{
		Handler:           h.callbackAuthMiddleware(callbackToken, mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = cbServer.Serve(ln)
	}()

	cmd := exec.Command(bunPath, scriptPath)
	cmd.Dir = bunDir
	cmd.Env = isolatedHostEnv(homeDir, configDir, dataDir, cacheDir, tmpDir)
	readyCh := make(chan []byte, 1)
	stdoutSink := &lineSink{readyCh: readyCh}
	stderrSink := &boundedBuffer{max: 8 << 10}
	cmd.Stdout = stdoutSink
	cmd.Stderr = stderrSink
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = cbServer.Close()
		_ = ln.Close()
		cleanupDir()
		return fmt.Errorf("connect opencode host stdin")
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = cbServer.Close()
		_ = ln.Close()
		cleanupDir()
		return fmt.Errorf("start opencode host")
	}
	waitCh := make(chan struct{})
	go func() {
		err := cmd.Wait()
		_ = err
		close(waitCh)
		h.mu.Lock()
		if h.cmd == cmd && h.waitCh == waitCh {
			h.exited = true
		}
		h.mu.Unlock()
	}()
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(dialCtx, "unix", hostSock)
		},
		DisableCompression:     true,
		ResponseHeaderTimeout:  0,
		IdleConnTimeout:        5 * time.Minute,
		ForceAttemptHTTP2:      false,
		MaxIdleConns:           32,
		MaxIdleConnsPerHost:    32,
		MaxResponseHeaderBytes: 1 << 20,
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	h.cmd = cmd
	h.stdin = stdin
	h.exited = false
	h.waitCh = waitCh
	h.runtimeDir = runtimeDir
	h.runtimeLink = layout.linkPath
	h.sockPath = hostSock
	h.hostToken = hostToken
	h.callbackSockPath = callbackSock
	h.callbackToken = callbackToken
	h.callbackSrv = cbServer
	h.callbackLn = ln
	h.client = client
	h.transport = transport

	startup := hostStartConfig{
		SocketPath:         hostSock,
		HostToken:          hostToken,
		CallbackSocketPath: callbackSock,
		CallbackToken:      callbackToken,
	}
	startupLine, err := json.Marshal(startup)
	if err != nil {
		h.stopLocked()
		return fmt.Errorf("encode opencode host startup config")
	}
	if _, err := stdin.Write(append(startupLine, '\n')); err != nil {
		h.stopLocked()
		return fmt.Errorf("send opencode host startup config")
	}

	select {
	case line := <-readyCh:
		var ready struct {
			Ready bool   `json:"ready"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(line), &ready); err != nil || !ready.Ready {
			msg := strings.TrimSpace(ready.Error)
			if msg == "" {
				msg = "host did not report ready"
			}
			h.stopLocked()
			return fmt.Errorf("opencode host startup failed: %s", truncate(msg, 200))
		}
	case <-waitCh:
		h.stopLocked()
		return fmt.Errorf("opencode host exited during startup")
	case <-startCtx.Done():
		h.stopLocked()
		return fmt.Errorf("opencode host startup timed out")
	}

	// Verify health before returning so callers never talk to a half-ready host.
	healthCtx, healthCancel := context.WithTimeout(startCtx, 5*time.Second)
	defer healthCancel()
	req, _ := http.NewRequestWithContext(healthCtx, http.MethodGet, "http://localhost/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+hostToken)
	resp, err := client.Do(req)
	if err != nil {
		h.stopLocked()
		return fmt.Errorf("opencode host health check failed")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	var health hostHealthResponse
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &health) != nil || !health.OK {
		h.stopLocked()
		return fmt.Errorf("opencode host health check failed")
	}
	return nil
}

func socketPathForProcess(abs, cwd string) string {
	if len(abs) <= 100 {
		return abs
	}
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, abs); err == nil && len(rel) <= 100 {
			return rel
		}
	}
	return abs
}

type hostRuntimeLayout struct {
	dir          string
	linkPath     string
	hostSock     string
	callbackSock string
	bunDir       string
}

func (l *hostRuntimeLayout) cleanup() {
	if l == nil {
		return
	}
	if l.linkPath != "" {
		_ = os.Remove(l.linkPath)
	}
	if l.dir != "" {
		_ = os.RemoveAll(l.dir)
	}
}

func createShortRuntimeLink(cwd, target string) (string, string, error) {
	if cwd == "" {
		return "", "", errors.New("current directory unavailable")
	}
	for attempt := 0; attempt < 16; attempt++ {
		tok, err := randomToken()
		if err != nil {
			return "", "", err
		}
		name := ".o" + tok[:8]
		linkAbs := filepath.Join(cwd, name)
		if err := os.Symlink(target, linkAbs); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", "", err
		}
		return name, linkAbs, nil
	}
	return "", "", errors.New("could not create short runtime link")
}

// createHostRuntime creates a private runtime directory and picks socket paths
// short enough for the platform's sun_path limit. When the temporary directory
// itself is under a long path, it places a short symlink in cwd and uses
// relative socket paths so both Go and Bun resolve the same private sockets.
func createHostRuntime(cwd string) (*hostRuntimeLayout, error) {
	if dir, err := os.MkdirTemp("", "cbop-"); err == nil {
		_ = os.Chmod(dir, 0o700)
		absCallback := filepath.Join(dir, "callback.sock")
		if len(absCallback) <= 100 {
			return &hostRuntimeLayout{
				dir:          dir,
				hostSock:     filepath.Join(dir, "host.sock"),
				callbackSock: absCallback,
				bunDir:       "",
			}, nil
		}
		if cwd != "" {
			if name, linkAbs, linkErr := createShortRuntimeLink(cwd, dir); linkErr == nil {
				return &hostRuntimeLayout{
					dir:          dir,
					linkPath:     linkAbs,
					hostSock:     filepath.Join(name, "host.sock"),
					callbackSock: filepath.Join(name, "callback.sock"),
					bunDir:       cwd,
				}, nil
			}
		}
		_ = os.RemoveAll(dir)
	}
	if dir, err := os.MkdirTemp("/tmp", "cbop-"); err == nil {
		_ = os.Chmod(dir, 0o700)
		absCallback := filepath.Join(dir, "callback.sock")
		if len(absCallback) <= 100 {
			return &hostRuntimeLayout{
				dir:          dir,
				hostSock:     filepath.Join(dir, "host.sock"),
				callbackSock: absCallback,
			}, nil
		}
		_ = os.RemoveAll(dir)
	}
	if cwd != "" {
		if dir, err := os.MkdirTemp(cwd, ".o"); err == nil {
			_ = os.Chmod(dir, 0o700)
			hostAbs := filepath.Join(dir, "host.sock")
			callbackAbs := filepath.Join(dir, "callback.sock")
			hostSock := socketPathForProcess(hostAbs, cwd)
			callbackSock := socketPathForProcess(callbackAbs, cwd)
			if len(hostSock) <= 100 && len(callbackSock) <= 100 {
				bunDir := ""
				if hostSock != hostAbs || callbackSock != callbackAbs {
					bunDir = cwd
				}
				return &hostRuntimeLayout{
					dir:          dir,
					hostSock:     hostSock,
					callbackSock: callbackSock,
					bunDir:       bunDir,
				}, nil
			}
			_ = os.RemoveAll(dir)
		}
	}
	return nil, errors.New("create opencode host runtime dir")
}

func isolatedHostEnv(home, config, data, cache, tmp string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + config,
		"XDG_DATA_HOME=" + data,
		"XDG_CACHE_HOME=" + cache,
		"TMPDIR=" + tmp,
		"TERM=dumb",
	}
	for _, key := range []string{
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
		"http_proxy", "https_proxy", "no_proxy", "all_proxy",
	} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}

func (h *bunHost) stopLocked() {
	if h.stdin != nil {
		_ = h.stdin.Close()
		h.stdin = nil
	}
	if h.cmd != nil {
		if proc := h.cmd.Process; proc != nil && h.procAliveLocked() {
			if h.killFast {
				_ = proc.Kill()
			} else {
				_ = proc.Signal(syscall.SIGTERM)
			}
		}
		if h.waitCh != nil {
			timeout := hostStopTimeout
			if h.killFast {
				timeout = time.Second
			}
			select {
			case <-h.waitCh:
			case <-time.After(timeout):
				if proc := h.cmd.Process; proc != nil {
					_ = proc.Kill()
				}
				select {
				case <-h.waitCh:
				case <-time.After(time.Second):
				}
			}
		}
		h.cmd = nil
		h.waitCh = nil
	}
	h.exited = false
	if h.callbackSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = h.callbackSrv.Shutdown(shutdownCtx)
		cancel()
		h.callbackSrv = nil
	}
	if h.callbackLn != nil {
		_ = h.callbackLn.Close()
		h.callbackLn = nil
	}
	if h.transport != nil {
		h.transport.CloseIdleConnections()
		h.transport = nil
	}
	h.client = nil
	if h.runtimeLink != "" {
		_ = os.Remove(h.runtimeLink)
		h.runtimeLink = ""
	}
	if h.runtimeDir != "" {
		_ = os.RemoveAll(h.runtimeDir)
		h.runtimeDir = ""
	}
	h.sockPath = ""
	h.hostToken = ""
	h.callbackSockPath = ""
	h.callbackToken = ""
}

func (h *bunHost) forceRestart(ctx context.Context) {
	h.mu.Lock()
	if !h.closed {
		h.stopLocked()
	}
	h.mu.Unlock()
}

type hostConn struct {
	client *http.Client
	token  string
}

func (h *bunHost) currentConn() (hostConn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client == nil || h.hostToken == "" {
		return hostConn{}, errors.New("opencode host is not running")
	}
	return hostConn{client: h.client, token: h.hostToken}, nil
}

func (h *bunHost) running() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.procAliveLocked() && h.client != nil
}

func (h *bunHost) doJSON(ctx context.Context, path string, payload any, out any, credRef string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode opencode host request")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := h.ensureStarted(ctx); err != nil {
			return err
		}
		conn, err := h.currentConn()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost"+path, bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("build opencode host request")
		}
		req.Header.Set("Authorization", "Bearer "+conn.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := conn.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt == 0 {
				h.forceRestart(ctx)
				continue
			}
			return fmt.Errorf("opencode host request failed")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt == 0 {
				h.forceRestart(ctx)
				continue
			}
			return fmt.Errorf("opencode host response failed")
		}
		if resp.StatusCode != http.StatusOK {
			msg := ""
			var he hostErrorResponse
			if json.Unmarshal(body, &he) == nil {
				msg = he.Error
			}
			if msg == "" {
				msg = fmt.Sprintf("host returned HTTP %d", resp.StatusCode)
			}
			return errors.New(h.sanitize(msg, credRef))
		}
		if out != nil {
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("decode opencode host response")
			}
		}
		return nil
	}
	return fmt.Errorf("opencode host request failed")
}

func (h *bunHost) sanitize(msg, credRef string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "opencode host request failed"
	}
	var values []string
	if h.secrets != nil && credRef != "" {
		if raw, err := h.secrets.Get(credRef); err == nil {
			values = append(values, ScrubValues(raw)...)
		}
	}
	if len(values) > 0 {
		msg = secret.ScrubText(msg, values...)
	}
	return truncate(msg, maxHostErrorLength)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func (h *bunHost) InspectPackage(ctx context.Context, entryPath string, options map[string]any) (InspectResult, error) {
	var resp hostInspectResponse
	if err := h.doJSON(ctx, "/v1/inspect", hostInspectRequest{EntryPath: entryPath, Options: options}, &resp, ""); err != nil {
		return InspectResult{}, err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return InspectResult{}, errors.New(h.sanitize(resp.Error, ""))
	}
	if strings.TrimSpace(resp.ProviderID) == "" {
		return InspectResult{}, errors.New("plugin did not declare a provider id")
	}
	return InspectResult{
		ProviderID:        resp.ProviderID,
		DisplayName:       resp.DisplayName,
		BaseURL:           resp.BaseURL,
		Models:            resp.Models,
		AuthMethods:       resp.AuthMethods,
		HasUsage:          resp.HasUsage,
		HasModelFilter:    resp.HasModelFilter,
		RawProviderConfig: resp.RawProviderConfig,
	}, nil
}

func (h *bunHost) AuthStart(ctx context.Context, req hostAuthStartRequest) (hostAuthStartResponse, error) {
	var resp hostAuthStartResponse
	if err := h.doJSON(ctx, "/v1/auth/start", req, &resp, ""); err != nil {
		return hostAuthStartResponse{}, err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return hostAuthStartResponse{}, errors.New(h.sanitize(resp.Error, ""))
	}
	return resp, nil
}

func (h *bunHost) AuthComplete(ctx context.Context, sessionID, input string) (hostAuthCompleteResponse, error) {
	var resp hostAuthCompleteResponse
	if err := h.doJSON(ctx, "/v1/auth/complete", hostAuthCompleteRequest{SessionID: sessionID, Input: input}, &resp, ""); err != nil {
		return hostAuthCompleteResponse{}, err
	}
	if !resp.OK && strings.TrimSpace(resp.Error) != "" {
		return resp, errors.New(h.sanitize(resp.Error, ""))
	}
	return resp, nil
}

func (h *bunHost) AuthCancel(ctx context.Context, sessionID string) error {
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := h.doJSON(ctx, "/v1/auth/cancel", hostAuthCancelRequest{SessionID: sessionID}, &resp, ""); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(h.sanitize(resp.Error, ""))
	}
	return nil
}

func (h *bunHost) Models(ctx context.Context, req hostModelsRequest, credRef string) ([]string, error) {
	var resp hostModelsResponse
	if err := h.doJSON(ctx, "/v1/models", req, &resp, credRef); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return nil, errors.New(h.sanitize(resp.Error, credRef))
	}
	models := append([]string(nil), resp.Models...)
	sort.Strings(models)
	return models, nil
}

func (h *bunHost) Usage(ctx context.Context, req hostUsageRequest, credRef string) (usageResult, error) {
	var resp usageResult
	if err := h.doJSON(ctx, "/v1/usage", req, &resp, credRef); err != nil {
		return usageResult{}, err
	}
	if strings.TrimSpace(resp.Error) != "" {
		return usageResult{}, errors.New(h.sanitize(resp.Error, credRef))
	}
	return resp, nil
}

func (h *bunHost) InvalidateAccount(ctx context.Context, accountHandle string) error {
	if accountHandle == "" || !h.running() {
		return nil
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := h.doJSON(ctx, "/v1/account/invalidate", hostAccountInvalidateRequest{AccountHandle: accountHandle}, &resp, ""); err != nil {
		return err
	}
	return nil
}

func (h *bunHost) FetchStream(ctx context.Context, fr FetchRequest) (*http.Response, error) {
	optionsHeader := ""
	if len(fr.Options) > 0 {
		raw, err := json.Marshal(fr.Options)
		if err != nil {
			return nil, fmt.Errorf("encode opencode provider options")
		}
		optionsHeader = base64.StdEncoding.EncodeToString(raw)
	}
	build := func(conn hostConn) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/fetch", bytes.NewReader(fr.Body))
		if err != nil {
			return nil, fmt.Errorf("build opencode fetch request")
		}
		for key, values := range fr.Headers {
			lower := strings.ToLower(key)
			if lower == "authorization" || lower == "proxy-authorization" || lower == "host" ||
				lower == "content-length" || lower == "connection" || lower == "transfer-encoding" ||
				strings.HasPrefix(lower, "x-crabbro-") {
				continue
			}
			for _, v := range values {
				req.Header.Add(key, v)
			}
		}
		req.Header.Set("Authorization", "Bearer "+conn.token)
		req.Header.Set(hostHeaderPackageID, fr.PackageID)
		req.Header.Set(hostHeaderEntryPath, fr.EntryPath)
		req.Header.Set(hostHeaderProviderID, fr.ProviderID)
		req.Header.Set(hostHeaderAccountHandle, fr.AccountHandle)
		req.Header.Set(hostHeaderTargetURL, fr.TargetURL)
		req.Header.Set(hostHeaderMethod, fr.Method)
		if optionsHeader != "" {
			req.Header.Set(hostHeaderOptions, optionsHeader)
		}
		return req, nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := h.ensureStarted(ctx); err != nil {
			return nil, err
		}
		conn, err := h.currentConn()
		if err != nil {
			return nil, err
		}
		req, err := build(conn)
		if err != nil {
			return nil, err
		}
		resp, err := conn.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if attempt == 0 {
				h.forceRestart(ctx)
				continue
			}
			return nil, fmt.Errorf("opencode host fetch failed")
		}
		return resp, nil
	}
	return nil, fmt.Errorf("opencode host fetch failed")
}

func writeCallbackJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (h *bunHost) callbackAuthMiddleware(callbackToken string, next http.Handler) http.Handler {
	want := []byte("Bearer " + callbackToken)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeCallbackJSON(w, http.StatusMethodNotAllowed, hostErrorResponse{Error: "method not allowed"})
			return
		}
		got := []byte(r.Header.Get("Authorization"))
		if len(got) != len(want) || subtle.ConstantTimeCompare(got, want) != 1 {
			writeCallbackJSON(w, http.StatusUnauthorized, hostErrorResponse{Error: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *bunHost) handleAuthGet(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid request"})
		return
	}
	var req authGetRequest
	if err := json.Unmarshal(body, &req); err != nil || req.AccountHandle == "" {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid request"})
		return
	}
	binding, ok := h.lookupBinding(req.AccountHandle)
	if !ok {
		writeCallbackJSON(w, http.StatusNotFound, hostErrorResponse{Error: "unknown account"})
		return
	}
	if h.secrets == nil {
		writeCallbackJSON(w, http.StatusInternalServerError, hostErrorResponse{Error: "secret store unavailable"})
		return
	}
	raw, err := h.secrets.Get(binding.CredentialRef)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeCallbackJSON(w, http.StatusOK, authGetResponse{Credential: nil})
			return
		}
		writeCallbackJSON(w, http.StatusInternalServerError, hostErrorResponse{Error: "credential read failed"})
		return
	}
	var cred map[string]any
	if err := json.Unmarshal([]byte(raw), &cred); err != nil || cred == nil {
		writeCallbackJSON(w, http.StatusOK, authGetResponse{Credential: nil})
		return
	}
	encoded, err := json.Marshal(cred)
	if err != nil {
		writeCallbackJSON(w, http.StatusInternalServerError, hostErrorResponse{Error: "credential read failed"})
		return
	}
	writeCallbackJSON(w, http.StatusOK, authGetResponse{Credential: encoded})
}

func (h *bunHost) handleAuthSet(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid request"})
		return
	}
	var req authSetRequest
	if err := json.Unmarshal(body, &req); err != nil || req.AccountHandle == "" || len(req.Credential) == 0 {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid request"})
		return
	}
	binding, ok := h.lookupBinding(req.AccountHandle)
	if !ok {
		writeCallbackJSON(w, http.StatusNotFound, hostErrorResponse{Error: "unknown account"})
		return
	}
	credential, err := ParseOAuthCredential(string(req.Credential))
	if err != nil {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid credential"})
		return
	}
	if credential.UpdatedAt == "" {
		credential.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	encoded, err := MarshalOAuthCredential(credential)
	if err != nil {
		writeCallbackJSON(w, http.StatusBadRequest, hostErrorResponse{Error: "invalid credential"})
		return
	}
	if h.secrets == nil {
		writeCallbackJSON(w, http.StatusInternalServerError, hostErrorResponse{Error: "secret store unavailable"})
		return
	}
	// Serialize secret writes with logout/replacement for this credentialRef
	// and re-verify inside the lock that the calling handle is still active.
	credMu := h.credLock(binding.CredentialRef)
	credMu.Lock()
	current, stillActive := h.lookupBinding(req.AccountHandle)
	if !stillActive || current != binding {
		credMu.Unlock()
		writeCallbackJSON(w, http.StatusConflict, hostErrorResponse{Error: "account handle is no longer active"})
		return
	}
	if err := h.secrets.Set(current.CredentialRef, encoded); err != nil {
		credMu.Unlock()
		writeCallbackJSON(w, http.StatusInternalServerError, hostErrorResponse{Error: "credential write failed"})
		return
	}
	if h.onAuthPersist != nil {
		h.onAuthPersist(current.ProviderID, current.CredentialRef)
	}
	credMu.Unlock()
	writeCallbackJSON(w, http.StatusOK, authSetResponse{OK: true})
}

type lineSink struct {
	mu      sync.Mutex
	buf     []byte
	readyCh chan []byte
	sent    bool
}

func (s *lineSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, p...)
	for {
		idx := bytes.IndexByte(s.buf, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), s.buf[:idx]...)
		s.buf = s.buf[idx+1:]
		if !s.sent {
			s.sent = true
			select {
			case s.readyCh <- line:
			default:
			}
		}
	}
	if len(s.buf) > 1<<20 {
		s.buf = s.buf[len(s.buf)-(1<<20):]
	}
	return len(p), nil
}

type boundedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
