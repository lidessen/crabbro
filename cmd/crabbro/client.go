package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lidessen/crabbro/pkg/client"
)

// clientConfig holds the connection configuration for the control API.
type clientConfig struct {
	UDSExplicit bool
	TCPExplicit bool
	UDS         string
	TCP         string
	Token       string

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
		candidates = append(candidates, filepath.Join(filepath.Dir(cfg.UDS), "api.token"))
	}
	return append(candidates, expandPath("~/.crabbro/api.token"))
}

// apiTokenFromFile reads the API token from the same local token files used by
// apiToken, without consulting explicit flags or environment variables.
func (cfg *clientConfig) apiTokenFromFile() string {
	for _, p := range cfg.apiTokenFilePaths() {
		if b, err := os.ReadFile(p); err == nil {
			if tok := strings.TrimSpace(string(b)); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func (cfg *clientConfig) apiToken() string {
	if cfg != nil && cfg.Token != "" {
		return cfg.Token
	}
	if env := os.Getenv("CRABBRO_API_TOKEN"); env != "" {
		return env
	}
	return cfg.apiTokenFromFile()
}

func (cfg *clientConfig) apiClient() *client.Client {
	tcp := cfg.TCP
	if cfg.UDSExplicit {
		tcp = ""
	}
	return client.New(client.Options{
		UDS:     cfg.UDS,
		TCP:     tcp,
		Token:   cfg.apiToken(),
		Timeout: 10 * time.Second,
	})
}

// doRequest performs an HTTP request to the control API, trying UDS first then
// falling back to TCP.
func doRequest(cfg *clientConfig, method, path string, body io.Reader) (*http.Response, error) {
	if cfg.UDSExplicit && cfg.UDS == "" {
		return nil, fmt.Errorf("explicit Unix socket path is empty")
	}
	return cfg.apiClient().Do(context.Background(), method, path, body)
}

// modelResponse reads a decision API response under the caller's context.
func modelResponse(ctx context.Context, cfg *clientConfig, path string, body io.Reader) (int, []byte, error) {
	if cfg.UDSExplicit && cfg.UDS == "" {
		return 0, nil, fmt.Errorf("explicit Unix socket path is empty")
	}
	resp, err := cfg.apiClient().DoWithoutTimeout(ctx, http.MethodPost, path, body)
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
