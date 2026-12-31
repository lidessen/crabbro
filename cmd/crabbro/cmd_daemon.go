package main

import (
	"encoding/json"
	"flag"
	"fmt"

	"github.com/lidessen/crabbro/internal/daemonctl"
	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func cmdDaemon(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro daemon <start|stop|install-service|uninstall-service|service-status>")
	}
	switch args[0] {
	case "start":
		return cmdDaemonStart(cfg, args[1:])
	case "stop":
		if err := parseNoArgs("daemon stop", "crabbro daemon stop", args[1:]); err != nil {
			return err
		}
		return cmdDaemonStop(cfg)
	case "install-service":
		return cmdDaemonInstallService(args[1:])
	case "uninstall-service":
		return cmdDaemonUninstallService(args[1:])
	case "service-status":
		return cmdDaemonServiceStatus(args[1:])
	default:
		return unknownCommandError("daemon", args[0], []string{"start", "stop", "install-service", "uninstall-service", "service-status"})
	}
}

func cmdDaemonStart(cfg *clientConfig, args []string) error {
	if cfg == nil {
		cfg = &clientConfig{UDS: expandPath(shared.DefaultUDSPath)}
	}
	if err := rejectPlaintextFlag(args, "gateway-token", "--gateway-token-file <path> or the CRABBRO_GATEWAY_TOKEN environment variable"); err != nil {
		return err
	}
	// Validate argv before reading configuration: a usage error must win over
	// a missing or malformed config file.
	spec, err := daemonStartSpecFor(cfg, args)
	if err != nil {
		return err
	}
	if _, err := settings.Load(filepath.Dir(expandPath(cfg.UDS))); err != nil {
		return err
	}
	if err := stopDaemon(cfg); err != nil {
		return fmt.Errorf("stop existing daemon: %w", err)
	}
	bin, err := findDaemonBin()
	if err != nil {
		return err
	}
	logPath := filepath.Join(filepath.Dir(cfg.UDS), "crabbrod.log")
	if err := os.MkdirAll(filepath.Dir(cfg.UDS), 0700); err != nil {
		return err
	}
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, spec.argv...)
	if len(spec.env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), spec.env)
	}
	detachDaemon(cmd)
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	defer logf.Close()
	pidPath := filepath.Join(filepath.Dir(cfg.UDS), "crabbrod.pid")
	ready := false
	defer func() {
		if !ready {
			_ = cmd.Process.Kill()
			_ = os.Remove(pidPath)
		}
	}()
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0600); err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		select {
		case err := <-waitCh:
			return fmt.Errorf("daemon exited early (%v); see %s", err, logPath)
		default:
		}
		resp, err := doRequest(cfg, http.MethodGet, "/v1/status", nil)
		if err == nil {
			var status shared.StatusResponse
			decodeErr := json.NewDecoder(resp.Body).Decode(&status)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && decodeErr == nil && status.PID == cmd.Process.Pid {
				ready = true
				if !status.GatewayEnabled {
					status.GatewayAddr = ""
				}
				return json.NewEncoder(cmdStdout()).Encode(struct {
					PID            int    `json:"pid"`
					ProxyAddr      string `json:"proxyAddr"`
					UDS            string `json:"uds"`
					GatewayEnabled bool   `json:"gatewayEnabled"`
					GatewayAddr    string `json:"gatewayAddr,omitempty"`
				}{status.PID, status.ProxyAddr, cfg.UDS, status.GatewayEnabled, status.GatewayAddr})
			}
		}
		last = err
		select {
		case err := <-waitCh:
			return fmt.Errorf("daemon exited early (%v); see %s", err, logPath)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if last != nil {
		return fmt.Errorf("daemon did not become ready: %w", last)
	}
	return fmt.Errorf("daemon did not become ready")
}

// daemonStartSpec is the child process invocation for `daemon start`:
// non-secret argv plus environment additions for credentials.
type daemonStartSpec struct {
	argv []string
	env  []string
}

// daemonStartArgs parses `daemon start` flags into crabbrod arguments.
func daemonStartArgs(cfg *clientConfig, args []string) ([]string, error) {
	spec, err := daemonStartSpecFor(cfg, args)
	if err != nil {
		return nil, err
	}
	return spec.argv, nil
}

func daemonStartSpecFor(cfg *clientConfig, args []string) (daemonStartSpec, error) {
	if err := rejectPlaintextFlag(args, "gateway-token", "--gateway-token-file <path> or the CRABBRO_GATEWAY_TOKEN environment variable"); err != nil {
		return daemonStartSpec{}, err
	}
	fs := flag.NewFlagSet("daemon start", flag.ContinueOnError)
	fs.Bool("mitm", false, "Override the saved HTTPS MITM enabled setting")
	fs.String("mitm-allow", "", "Override the saved MITM allow patterns with a comma-separated list")
	fs.String("mitm-deny", "", "Override the saved MITM deny patterns with a comma-separated list")
	proxyAddr := fs.String("proxy-addr", shared.DefaultProxyAddr, "Proxy listen address")
	gatewayAddr := fs.String("gateway-addr", shared.DefaultGatewayAddr, "Gateway listen address ('off' disables)")
	gatewayTokenFile := fs.String("gateway-token-file", "", "Path to a mode-0600 file containing the gateway bearer/API token (required for non-loopback listen)")
	gatewayTrustedProxies := fs.String("gateway-trusted-proxies", "", "Comma-separated trusted proxy IPs/CIDRs for gateway client IP extraction")
	gatewayNoAuthCIDRs := fs.String("gateway-no-auth-cidrs", "", "Comma-separated client IPs/CIDRs allowed tokenless gateway access")
	if err := parseFlags(fs, args); err != nil {
		return daemonStartSpec{}, err
	}
	if fs.NArg() != 0 {
		return daemonStartSpec{}, usageErrorf("usage.invalid_arguments", "usage: crabbro daemon start [options]")
	}
	argv := []string{"--uds-path", cfg.UDS}
	if cfg.TCPExplicit {
		argv = append(argv, "--tcp-addr", cfg.TCP)
	}
	spec := daemonStartSpec{}
	tokenFileExplicit := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "proxy-addr":
			if *proxyAddr != "" {
				argv = append(argv, "--proxy-addr", *proxyAddr)
			}
		case "mitm", "mitm-allow", "mitm-deny":
			argv = append(argv, "--"+f.Name+"="+f.Value.String())
		case "gateway-addr":
			if *gatewayAddr != "" {
				argv = append(argv, "--gateway-addr", *gatewayAddr)
			}
		case "gateway-token-file":
			tokenFileExplicit = true
		case "gateway-trusted-proxies":
			argv = append(argv, "--gateway-trusted-proxies", *gatewayTrustedProxies)
		case "gateway-no-auth-cidrs":
			argv = append(argv, "--gateway-no-auth-cidrs", *gatewayNoAuthCIDRs)
		}
	})
	if tokenFileExplicit {
		path := expandPath(strings.TrimSpace(*gatewayTokenFile))
		if path == "" {
			return daemonStartSpec{}, fmt.Errorf("--gateway-token-file requires a path")
		}
		tok, err := shared.ReadCredentialFile(path, "gateway token file", 4096)
		if err != nil {
			return daemonStartSpec{}, fmt.Errorf("--gateway-token-file: %w", err)
		}
		if tok == "" {
			return daemonStartSpec{}, fmt.Errorf("--gateway-token-file: gateway token file %s is empty", path)
		}
		spec.env = append(spec.env, "CRABBRO_GATEWAY_TOKEN="+tok)
	}
	spec.argv = argv
	return spec, nil
}

// mergeEnv returns base with keys from extra overridden by extra.
func mergeEnv(base, extra []string) []string {
	override := make(map[string]bool, len(extra))
	for _, entry := range extra {
		if key, _, ok := strings.Cut(entry, "="); ok {
			override[key] = true
		}
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		if key, _, ok := strings.Cut(entry, "="); ok && override[key] {
			continue
		}
		out = append(out, entry)
	}
	return append(out, extra...)
}

func cmdDaemonStop(cfg *clientConfig) error {
	return stopDaemon(cfg)
}

func stopDaemon(cfg *clientConfig) error {
	pid, err := daemonctl.Stop(cfg.UDS, func() (int, error) {
		status, err := daemonStatus(cfg)
		return status.PID, err
	})
	if err == nil && pid != 0 {
		fmt.Fprintf(cmdStdout(), "{\"stopped\":true,\"pid\":%d}\n", pid)
	}
	return err
}

func daemonStatus(cfg *clientConfig) (shared.StatusResponse, error) {
	var status shared.StatusResponse
	resp, err := doRequest(cfg, http.MethodGet, "/v1/status", nil)
	if err != nil {
		return status, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status, fmt.Errorf("daemon status: %s", resp.Status)
	}
	err = json.NewDecoder(resp.Body).Decode(&status)
	return status, err
}

func findDaemonBin() (string, error) {
	self, _ := os.Executable()
	return findDaemonBinFrom(self)
}

func findDaemonBinFrom(self string) (string, error) {
	if self != "" {
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			self = resolved
		}
		cand := filepath.Join(filepath.Dir(self), "crabbrod")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("crabbrod"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("crabbrod not found next to crabbro or on PATH")
}
