package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const claudeUsageOutputLimit = 512 << 10

var (
	claudeQuotaModelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 ._+-]{0,63}$`)
	claudeQuotaCurrency  = regexp.MustCompile(`^[A-Z]{3}$`)
)

type claudeSubscriptionWindow struct {
	name    string
	used    float64
	resetAt time.Time
}

type claudeSubscriptionSnapshot struct {
	plan    string
	readAt  time.Time
	windows []claudeSubscriptionWindow
	credits *claudeSubscriptionCredits
}

type claudeSubscriptionCredits struct {
	spentCents, limitCents float64
	currency               string
	resetAt                time.Time
}

type claudeSubscriptionState struct {
	snapshot   claudeSubscriptionSnapshot
	refreshing bool
	err        string
}

func (s *claudeSubscriptionState) complete(snapshot claudeSubscriptionSnapshot, err error) {
	s.refreshing = false
	if err != nil {
		s.err = err.Error()
		return
	}
	s.err = ""
	s.snapshot = snapshot
}

func claudeUsageBinary() (string, error) {
	if path, err := exec.LookPath("claude"); err == nil && filepath.IsAbs(path) {
		return path, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{"/opt/homebrew/bin/claude", "/usr/local/bin/claude"}
	if home != "" {
		candidates = append([]string{filepath.Join(home, ".local", "bin", "claude")}, candidates...)
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return path, nil
		}
	}
	return "", errors.New("Claude Code was not found on this computer.")
}

func readClaudeSubscription(ctx context.Context) (claudeSubscriptionSnapshot, error) {
	binary, err := claudeUsageBinary()
	if err != nil {
		return claudeSubscriptionSnapshot{}, err
	}
	return runClaudeSubscription(ctx, binary)
}

func runClaudeSubscription(ctx context.Context, binary string) (claudeSubscriptionSnapshot, error) {
	dir, err := os.MkdirTemp("", "crabbro-claude-usage-")
	if err != nil {
		return claudeSubscriptionSnapshot{}, errors.New("Could not prepare the Claude Code usage check.")
	}
	defer os.RemoveAll(dir)

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	authData, authErr := claudeUsageCommand(ctx, binary, dir, "auth", "status")
	var auth struct {
		LoggedIn         bool   `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		SubscriptionType string `json:"subscriptionType"`
	}
	authParseErr := json.Unmarshal(authData, &auth)
	if authParseErr == nil && (!auth.LoggedIn || auth.AuthMethod != "claude.ai") {
		return claudeSubscriptionSnapshot{}, errors.New("Sign in to Claude Code with a Claude subscription to see its usage.")
	}
	if authErr != nil || authParseErr != nil {
		return claudeSubscriptionSnapshot{}, claudeUsageError(ctx, "Could not check the local Claude Code sign-in.")
	}

	data, err := claudeUsageCommand(ctx, binary, dir, "--no-session-persistence", "--strict-mcp-config",
		"--tools", "", "--output-format", "json", "--verbose", "-p", "--", "/usage")
	if err != nil {
		return claudeSubscriptionSnapshot{}, claudeUsageError(ctx, "Could not run Claude Code /usage. Check the local sign-in and CLI version.")
	}
	snapshot, err := parseClaudeSubscription(data)
	if err == nil {
		snapshot.readAt = time.Now()
		snapshot.plan = claudeSubscriptionPlan(auth.SubscriptionType)
	}
	return snapshot, err
}

func claudeUsageCommand(ctx context.Context, binary, dir string, args ...string) ([]byte, error) {
	// Run the built-in command in an empty directory. Claude Code owns its
	// login; the probe does not load project settings, tools or MCP servers.
	args = append([]string{"--safe-mode", "--setting-sources", ""}, args...)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = claudeUsageEnv(cmd.Environ())
	cmd.WaitDelay = time.Second
	var stdout claudeUsageOutput
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.Bytes(), err
}

func claudeUsageError(ctx context.Context, message string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		message = "The Claude Code usage check timed out."
	}
	return errors.New(message)
}

func claudeSubscriptionPlan(plan string) string {
	switch plan {
	case "free":
		return "Free"
	case "pro":
		return "Pro"
	case "max":
		return "Max"
	case "ultra":
		return "Ultra"
	case "team":
		return "Team"
	case "enterprise":
		return "Enterprise"
	}
	return ""
}

func claudeUsageEnv(parent []string) []string {
	// Retain the local profile and ordinary system settings. API keys and
	// gateway/provider overrides from the launching shell are excluded.
	env := []string{"DISABLE_AUTOUPDATER=1", "DISABLE_ERROR_REPORTING=1"}
	for _, pair := range parent {
		key, value, _ := strings.Cut(pair, "=")
		switch key {
		case "HOME", "PATH", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TZ",
			"TMPDIR", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "SYSTEMROOT", "SystemRoot",
			"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "DO_NOT_TRACK", "DISABLE_TELEMETRY",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy":
			env = append(env, pair)
		case "CLAUDE_CONFIG_DIR":
			if filepath.IsAbs(value) {
				env = append(env, pair)
			}
		}
	}
	return env
}

type claudeUsageOutput struct {
	bytes.Buffer
}

func (b *claudeUsageOutput) Write(data []byte) (int, error) {
	if len(data) > claudeUsageOutputLimit-b.Len() {
		return 0, errors.New("Claude Code usage output exceeded its limit")
	}
	return b.Buffer.Write(data)
}

type claudeUsageMessage struct {
	Type   string `json:"type"`
	Failed bool   `json:"is_error"`
	Report *struct {
		RateLimits *claudeUsageRateLimits `json:"rate_limits"`
	} `json:"usage_report"`
}

type claudeUsageRateLimits struct {
	Limits     []claudeUsageLimit `json:"limits"`
	ExtraUsage *struct {
		Enabled  bool     `json:"is_enabled"`
		Spent    *float64 `json:"used_credits"`
		Limit    *float64 `json:"monthly_limit"`
		Currency string   `json:"currency"`
		ResetAt  string   `json:"resets_at"`
	} `json:"extra_usage"`
}

type claudeUsageLimit struct {
	Kind    string   `json:"kind"`
	Model   string   `json:"model"`
	Percent *float64 `json:"percent"`
	ResetAt string   `json:"resets_at"`
}

func parseClaudeSubscription(data []byte) (claudeSubscriptionSnapshot, error) {
	var messages []claudeUsageMessage
	if err := json.Unmarshal(data, &messages); err != nil {
		return claudeSubscriptionSnapshot{}, errors.New("Claude Code returned an unreadable usage report.")
	}
	var report *claudeUsageRateLimits
	for _, message := range messages {
		if message.Type == "result" && message.Failed {
			return claudeSubscriptionSnapshot{}, errors.New("Claude Code could not read the subscription quota.")
		}
		if message.Type == "assistant" && message.Report != nil && message.Report.RateLimits != nil {
			report = message.Report.RateLimits
		}
	}
	snapshot := claudeSubscriptionSnapshot{credits: report.subscriptionCredits()}
	if report == nil || (report.Limits == nil && snapshot.credits == nil) {
		return claudeSubscriptionSnapshot{}, errors.New("Claude Code did not report subscription quota. Check the local sign-in and CLI version.")
	}
	for _, limit := range report.Limits {
		name := claudeQuotaWindowName(limit)
		if name == "" || limit.Percent == nil || *limit.Percent < 0 || *limit.Percent > 100 {
			continue
		}
		window := claudeSubscriptionWindow{name: name, used: *limit.Percent}
		if resetAt, err := time.Parse(time.RFC3339, limit.ResetAt); err == nil {
			window.resetAt = resetAt
		}
		snapshot.windows = append(snapshot.windows, window)
	}
	if len(report.Limits) > 0 && len(snapshot.windows) == 0 && snapshot.credits == nil {
		return claudeSubscriptionSnapshot{}, errors.New("Claude Code returned no readable subscription windows.")
	}
	return snapshot, nil
}

func (r *claudeUsageRateLimits) subscriptionCredits() *claudeSubscriptionCredits {
	if r == nil {
		return nil
	}
	extra := r.ExtraUsage
	if extra == nil || !extra.Enabled || extra.Spent == nil || extra.Limit == nil || *extra.Spent < 0 || *extra.Limit < 0 {
		return nil
	}
	credits := &claudeSubscriptionCredits{spentCents: *extra.Spent, limitCents: *extra.Limit}
	if currency := strings.ToUpper(extra.Currency); claudeQuotaCurrency.MatchString(currency) {
		credits.currency = currency
	}
	credits.resetAt, _ = time.Parse(time.RFC3339, extra.ResetAt)
	return credits
}

func claudeQuotaWindowName(limit claudeUsageLimit) string {
	switch limit.Kind {
	case "session":
		return "5-hour session"
	case "weekly_all":
		return "Weekly"
	case "weekly_scoped":
		if claudeQuotaModelName.MatchString(limit.Model) {
			return "Weekly · " + limit.Model
		}
	}
	return ""
}
