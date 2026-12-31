package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/client"
)

// clientConfig holds the connection configuration for the control API.
type clientConfig struct {
	UDSExplicit bool
	TCPExplicit bool
	UDS         string
	TCP         string
	// Token is set programmatically (tests and embedders). Credentials from
	// the command line are never accepted as plaintext values.
	Token string
	// TokenFile is the --api-token-file path, a non-secret path to a mode-0600
	// file containing the bearer token.
	TokenFile string
	// TokenFileExplicit records that --api-token-file was supplied on the CLI
	// (including an explicitly empty value, which must fail closed).
	TokenFileExplicit bool

	// Global output/interaction mode resolved by Main's pre-scan. Machine JSON
	// is the default; Pretty is only true when the caller explicitly passed
	// --pretty without --json. JSONExplicit records an explicit --json.
	JSONExplicit  bool
	Pretty        bool
	NoInteractive bool
	Color         string
}

// machineOutput reports whether the canonical CLI mode is machine JSON. JSON is
// the default; explicit --json always wins; only explicit --pretty (without
// --json) selects human output.
func (cfg *clientConfig) machineOutput() bool {
	if cfg == nil {
		return true
	}
	if cfg.JSONExplicit {
		return true
	}
	return !cfg.Pretty
}

// isJSON reports whether machine output should be used. Machine output is the
// default, and a command-local --json flag always forces it.
func (cfg *clientConfig) isJSON(local bool) bool {
	return local || cfg.machineOutput()
}

// isPretty reports whether human-readable output was explicitly requested.
// Explicit --json always wins over --pretty.
func (cfg *clientConfig) isPretty(local bool) bool {
	if cfg != nil && cfg.JSONExplicit {
		return false
	}
	if local {
		return true
	}
	if cfg == nil {
		return false
	}
	return cfg.Pretty
}

// colorEnabled resolves the effective ANSI color policy. JSON mode always
// disables color. Explicit --color always/never overrides environment and TTY
// detection; auto honors NO_COLOR, CLICOLOR_FORCE/FORCE_COLOR, TERM=dumb, and
// terminal detection in that order.
func (cfg *clientConfig) colorEnabled() bool {
	return cfg.colorEnabledFor(cmdStdout())
}

// colorEnabled is the package-level shorthand used by CLI helpers.
func colorEnabled(cfg *clientConfig) bool {
	return cfg.colorEnabled()
}

func (cfg *clientConfig) colorEnabledFor(w io.Writer) bool {
	if cfg.machineOutput() {
		return false
	}
	mode := "auto"
	if cfg != nil && cfg.Color != "" {
		mode = cfg.Color
	}
	switch mode {
	case "never":
		return false
	case "always":
		return true
	case "auto", "":
	default:
		return false
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if forcedColorEnv() {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	return tuiIsTerminal(w)
}

func forcedColorEnv() bool {
	for _, key := range []string{"CLICOLOR_FORCE", "FORCE_COLOR"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v != "" && v != "0" {
			return true
		}
	}
	return false
}

// apiTokenFilePaths returns the token-file candidates in resolution order.
func (cfg *clientConfig) apiTokenFilePaths() []string {
	candidates := []string{}
	if cfg != nil && cfg.UDS != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(expandPath(cfg.UDS)), "api.token"))
	}
	return append(candidates, shared.HomePath("api.token"))
}

// apiToken resolves the control API bearer token using strict precedence:
// programmatic value > --api-token-file > CRABBRO_API_TOKEN > api.token next to
// the socket > $CRABBRO_HOME/api.token (default ~/.crabbro/api.token). Token files fail closed when their
// permissions allow group or other access.
func (cfg *clientConfig) apiToken() (string, error) {
	if cfg == nil {
		return "", nil
	}
	if cfg.Token != "" {
		return cfg.Token, nil
	}
	if cfg.TokenFileExplicit && strings.TrimSpace(cfg.TokenFile) == "" {
		return "", fmt.Errorf("--api-token-file requires a non-empty path")
	}
	if cfg.TokenFile != "" {
		path := expandPath(cfg.TokenFile)
		tok, err := shared.ReadCredentialFile(path, "api token file", shared.DefaultMaxCredentialFileBytes)
		if err != nil {
			return "", fmt.Errorf("--api-token-file: %w", err)
		}
		if tok == "" {
			return "", fmt.Errorf("--api-token-file: api token file %s is empty", path)
		}
		return tok, nil
	}
	if env := strings.TrimSpace(os.Getenv("CRABBRO_API_TOKEN")); env != "" {
		return env, nil
	}
	for _, p := range cfg.apiTokenFilePaths() {
		tok, err := shared.ReadCredentialFile(p, "api token file", shared.DefaultMaxCredentialFileBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", err
		}
		if tok != "" {
			return tok, nil
		}
	}
	return "", nil
}

// apiTokenFromFile reads the API token from the same local token files used by
// apiToken (including an explicit token file), without consulting environment
// variables. Read errors are ignored; callers use this only for scrubbing.
func (cfg *clientConfig) apiTokenFromFile() string {
	if cfg == nil {
		return ""
	}
	paths := []string{}
	if cfg.TokenFile != "" {
		paths = append(paths, expandPath(cfg.TokenFile))
	}
	paths = append(paths, cfg.apiTokenFilePaths()...)
	for _, p := range paths {
		if tok, err := shared.ReadCredentialFile(p, "api token file", shared.DefaultMaxCredentialFileBytes); err == nil && tok != "" {
			return tok
		}
	}
	return ""
}

func (cfg *clientConfig) apiClient() (*client.Client, error) {
	token, err := cfg.apiToken()
	if err != nil {
		return nil, err
	}
	uds := cfg.UDS
	tcp := cfg.TCP
	if cfg.UDSExplicit {
		tcp = ""
	}
	// Explicit --tcp-addr overrides the default UDS transport unless the user
	// also explicitly selected a Unix socket path.
	if cfg.TCPExplicit && !cfg.UDSExplicit {
		uds = ""
	}
	return client.New(client.Options{
		UDS:     uds,
		TCP:     tcp,
		Token:   token,
		Timeout: 10 * time.Second,
	}), nil
}

// doRequest performs an HTTP request to the control API under ctx.
func doRequestContext(ctx context.Context, cfg *clientConfig, method, path string, body io.Reader) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.UDSExplicit && cfg.UDS == "" {
		return nil, fmt.Errorf("explicit Unix socket path is empty")
	}
	c, err := cfg.apiClient()
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, method, path, body)
}

// doRequest performs an HTTP request to the control API using the background
// context. Destructive operations and cancelable flows use doRequestContext.
func doRequest(cfg *clientConfig, method, path string, body io.Reader) (*http.Response, error) {
	return doRequestContext(context.Background(), cfg, method, path, body)
}

// modelResponse reads a decision API response under the caller's context.
func modelResponse(ctx context.Context, cfg *clientConfig, path string, body io.Reader) (int, []byte, error) {
	if cfg.UDSExplicit && cfg.UDS == "" {
		return 0, nil, fmt.Errorf("explicit Unix socket path is empty")
	}
	c, err := cfg.apiClient()
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.DoWithoutTimeout(ctx, http.MethodPost, path, body)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

// formatDuration formats seconds as a human-readable duration string.
func formatDuration(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	secs := int(d.Seconds()) % 60

	parts := []string{}
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	if secs > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", secs))
	}
	return strings.Join(parts, " ")
}

// expandPath expands ~ to the user's home directory.
func expandPath(path string) string {
	if len(path) > 1 && path[0] == '~' {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}
