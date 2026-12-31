package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
)

const configUsage = `usage: crabbro config <subcommand> [options]

Daemon settings ($CRABBRO_HOME/config.yaml; default ~/.crabbro/config.yaml):
  list [--json]                     List all settings, effective values, sources, and apply modes
  get <key> [--json]                Print one setting's effective value
  set <key> <value> [--json]        Update a setting (applies live/reloads when daemon is running)
  unset <key> [--json]              Reset a setting back to its built-in default
  path                              Print the absolute path to config.yaml

Declarative YAML documents (rules, scope, gateway plans/routes/policies):
  status [--gateway|--gateway-plan|--gateway-route|--gateway-policies|--scope]
  draft <file> [--gateway-plan|--gateway-route|--gateway-policies|--scope]
  validate <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]
  commit <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]
  discard <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]`

func cmdConfig(cfg *clientConfig, args []string) error {
	return cmdConfigTo(cfg, args, cmdStdout())
}

func cmdConfigTo(cfg *clientConfig, args []string, out io.Writer) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro config <subcommand> [options]")
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Fprintln(out, configUsage)
		return nil
	case "list", "ls":
		return cmdConfigList(cfg, args[1:], out)
	case "get":
		return cmdConfigGet(cfg, args[1:], out)
	case "set":
		return cmdConfigSet(cfg, args[1:], out)
	case "unset":
		return cmdConfigUnset(cfg, args[1:], out)
	case "path":
		if err := parseNoArgs("config path", "crabbro config path", args[1:]); err != nil {
			return err
		}
		path := settings.Path(configStateDir(cfg))
		if cfg.isJSON(false) {
			return json.NewEncoder(out).Encode(map[string]string{"path": path})
		}
		fmt.Fprintln(out, path)
		return nil
	case "status":
		kind, rest, err := parseConfigKindFlags(args[1:])
		if err != nil {
			return err
		}
		if len(rest) == 1 && (rest[0] == "allow" || rest[0] == "deny") && kind == "" {
			kind = "&kind=scope"
		}
		if len(rest) != 0 && !(len(rest) == 1 && kind == "&kind=scope") {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro config status [--gateway|--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		path := "/v1/config/status"
		if kind != "" {
			path += "?" + strings.TrimPrefix(kind, "&")
		}
		return printAPI(cfg, http.MethodGet, path, nil)
	case "validate", "commit", "discard":
		kind, rest, err := parseConfigKindFlags(args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			return usageErrorf("usage.missing_argument", "usage: crabbro config %s <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]", args[0])
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/"+args[0]+"?id="+rest[0]+kind, nil)
	case "draft":
		// Validate argv before touching the filesystem: stage-1 flag errors
		// must win over missing files or unreadable paths.
		kind, rest, err := parseConfigKindFlags(args[1:])
		if err != nil {
			return err
		}
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			return usageErrorf("usage.missing_argument", "usage: crabbro config draft <file> [--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		filePath := rest[0]
		b, err := os.ReadFile(filePath)
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(strings.TrimSuffix(fileBase(filePath), ".draft"), ".yaml")
		if kind == "" {
			switch {
			case strings.Contains(filePath, "/gateway/plans/") || strings.Contains(filePath, "/plans/"):
				kind = "&kind=gateway-plan"
			case strings.Contains(filePath, "/gateway/routes/") || strings.Contains(filePath, "/routes/"):
				kind = "&kind=gateway-route"
			case id == "policies" && (strings.Contains(filePath, "/gateway/") || strings.HasSuffix(filePath, "policies.yaml")):
				kind = "&kind=gateway-policies"
			case strings.Contains(filePath, "/scope/"):
				kind = "&kind=scope"
			}
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/draft?id="+id+kind, bytes.NewReader(b))
	default:
		return unknownCommandError("config", args[0], []string{"list", "get", "set", "unset", "path", "status", "draft", "validate", "commit", "discard"})
	}
}

// parseConfigKindFlags validates declarative document kind flags and returns
// the resulting API query fragment plus remaining positional arguments.
func parseConfigKindFlags(args []string) (kind string, rest []string, err error) {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.Bool("gateway", false, "Select the gateway document kind")
	fs.Bool("gateway-plan", false, "Select the gateway plan document kind")
	fs.Bool("gateway-route", false, "Select the gateway route document kind")
	fs.Bool("gateway-policies", false, "Select the gateway policies document kind")
	fs.Bool("scope", false, "Select the scope document kind")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return "", nil, err
	}
	selected := 0
	fs.Visit(func(f *flag.Flag) {
		selected++
		switch f.Name {
		case "gateway":
			kind = "&kind=gateway"
		case "gateway-plan":
			kind = "&kind=gateway-plan"
		case "gateway-route":
			kind = "&kind=gateway-route"
		case "gateway-policies":
			kind = "&kind=gateway-policies"
		case "scope":
			kind = "&kind=scope"
		}
	})
	if selected > 1 {
		return "", nil, usageErrorf("usage.invalid_arguments", "specify at most one config kind flag")
	}
	return kind, fs.Args(), nil
}

func configKind(args []string) string {
	for _, a := range args {
		switch a {
		case "--gateway-plan":
			return "&kind=gateway-plan"
		case "--gateway-route":
			return "&kind=gateway-route"
		case "--gateway-policies":
			return "&kind=gateway-policies"
		case "--gateway":
			return "&kind=gateway"
		case "--scope", "allow", "deny":
			return "&kind=scope"
		}
	}
	return ""
}

func fileBase(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func configStateDir(cfg *clientConfig) string {
	return shared.HomeDir()
}

func isDaemonUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "connect:")
}

func fetchSettingsOnlineOrOffline(cfg *clientConfig) (shared.SettingsResponse, bool, error) {
	if cfg != nil {
		resp, err := doRequest(cfg, http.MethodGet, "/v1/settings", nil)
		if err == nil {
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return shared.SettingsResponse{}, true, fmt.Errorf("%s", strings.TrimSpace(string(raw)))
			}
			var out shared.SettingsResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				return shared.SettingsResponse{}, true, err
			}
			return out, true, nil
		}
		if !isDaemonUnreachable(err) {
			return shared.SettingsResponse{}, false, err
		}
	}

	stateDir := configStateDir(cfg)
	loaded, err := settings.Load(stateDir)
	if err != nil {
		return shared.SettingsResponse{}, false, err
	}
	res, err := settings.ResolveEnv(loaded, nil, nil)
	if err != nil {
		return shared.SettingsResponse{}, false, err
	}
	entries := make([]shared.SettingEntry, len(res.Entries))
	for i, e := range res.Entries {
		entries[i] = shared.SettingEntry{
			Key:         e.Key,
			Type:        e.Type,
			ApplyMode:   e.ApplyMode,
			Description: e.Description,
			Value:       e.Value,
			Saved:       e.Saved,
			Default:     e.Default,
			Source:      e.Source,
		}
	}
	return shared.SettingsResponse{
		Path:     settings.Path(stateDir),
		Settings: entries,
	}, false, nil
}

func patchSettingsOnlineOrOffline(cfg *clientConfig, patch map[string]any) (shared.SettingsPatchResponse, bool, error) {
	if cfg != nil {
		body, err := json.Marshal(shared.SettingsPatchRequest{Settings: patch})
		if err != nil {
			return shared.SettingsPatchResponse{}, false, err
		}
		resp, err := doRequest(cfg, http.MethodPatch, "/v1/settings", bytes.NewReader(body))
		if err == nil {
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return shared.SettingsPatchResponse{}, true, fmt.Errorf("%s", strings.TrimSpace(string(raw)))
			}
			var out shared.SettingsPatchResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				return shared.SettingsPatchResponse{}, true, err
			}
			return out, true, nil
		}
		if !isDaemonUnreachable(err) {
			return shared.SettingsPatchResponse{}, false, err
		}
	}

	stateDir := configStateDir(cfg)
	loaded, err := settings.Load(stateDir)
	if err != nil {
		return shared.SettingsPatchResponse{}, false, err
	}
	nextDoc, touched, err := settings.ApplyPatch(loaded.File, patch)
	if err != nil {
		return shared.SettingsPatchResponse{}, false, err
	}
	savedDoc, err := settings.SaveFile(stateDir, nextDoc)
	if err != nil {
		return shared.SettingsPatchResponse{}, false, err
	}
	nextLoaded := loaded
	nextLoaded.File = savedDoc
	nextLoaded.FileExists = true
	res, err := settings.ResolveEnv(nextLoaded, nil, nil)
	if err != nil {
		return shared.SettingsPatchResponse{}, false, err
	}
	entries := make([]shared.SettingEntry, len(res.Entries))
	for i, e := range res.Entries {
		entries[i] = shared.SettingEntry{
			Key:         e.Key,
			Type:        e.Type,
			ApplyMode:   e.ApplyMode,
			Description: e.Description,
			Value:       e.Value,
			Saved:       e.Saved,
			Default:     e.Default,
			Source:      e.Source,
		}
	}
	return shared.SettingsPatchResponse{
		Path:            settings.Path(stateDir),
		Settings:        entries,
		RestartRequired: touched,
	}, false, nil
}

func cmdConfigList(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("config list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro config list [--json]")
	}
	emitJSON := cfg.isJSON(*asJSON)
	resp, _, err := fetchSettingsOnlineOrOffline(cfg)
	if err != nil {
		return err
	}
	if emitJSON {
		return json.NewEncoder(out).Encode(resp)
	}
	rows := make([][]string, 0, len(resp.Settings))
	for _, e := range resp.Settings {
		val := formatSettingValue(e.Value)
		if e.Source == settings.SourceFlag && e.Saved != nil {
			val += fmt.Sprintf(" (saved: %s)", formatSettingValue(e.Saved))
		}
		rows = append(rows, []string{e.Key, val, e.Source, e.ApplyMode, e.Description})
	}
	return writeHumanTable(out, []string{"KEY", "VALUE", "SOURCE", "APPLY", "DESCRIPTION"}, rows)
}

func cmdConfigGet(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("config get", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	emitJSON := cfg.isJSON(*asJSON)
	key, err := resolvePositionalID(leading, fs, "crabbro config get <key> [--json]")
	if err != nil {
		return err
	}
	if _, ok := settings.LookupSpec(key); !ok {
		return fmt.Errorf("unknown setting %q (run 'crabbro config list' to see all keys)", key)
	}
	resp, _, err := fetchSettingsOnlineOrOffline(cfg)
	if err != nil {
		return err
	}
	for _, e := range resp.Settings {
		if e.Key == key {
			if emitJSON {
				return json.NewEncoder(out).Encode(e)
			}
			fmt.Fprintln(out, humanText(formatSettingValue(e.Value)))
			return nil
		}
	}
	return fmt.Errorf("setting %q not found", key)
}

func cmdConfigSet(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("config set", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	pos := fs.Args()
	if len(pos) != 2 {
		return usageErrorf("usage.missing_argument", "usage: crabbro config set <key> <value> [--json]")
	}
	emitJSON := cfg.isJSON(*asJSON)
	key, rawVal := strings.TrimSpace(pos[0]), pos[1]
	typedVal, err := settings.ParseCLIValue(key, rawVal)
	if err != nil {
		return err
	}
	resp, online, err := patchSettingsOnlineOrOffline(cfg, map[string]any{key: typedVal})
	if err != nil {
		return err
	}
	if emitJSON {
		return json.NewEncoder(out).Encode(resp)
	}
	var current any = typedVal
	for _, e := range resp.Settings {
		if e.Key == key {
			current = e.Value
			break
		}
	}
	if !online {
		fmt.Fprintf(out, "%s = %s (saved to %s; daemon is not running)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
		return nil
	}
	if len(resp.RestartRequired) > 0 {
		fmt.Fprintf(out, "%s = %s (saved to %s; restart crabbrod to apply)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
		return nil
	}
	fmt.Fprintf(out, "%s = %s (applied and saved to %s)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
	return nil
}

func cmdConfigUnset(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("config unset", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	emitJSON := cfg.isJSON(*asJSON)
	key, err := resolvePositionalID(leading, fs, "crabbro config unset <key> [--json]")
	if err != nil {
		return err
	}
	if _, ok := settings.LookupSpec(key); !ok {
		return fmt.Errorf("unknown setting %q (run 'crabbro config list' to see all keys)", key)
	}
	resp, online, err := patchSettingsOnlineOrOffline(cfg, map[string]any{key: nil})
	if err != nil {
		return err
	}
	if emitJSON {
		return json.NewEncoder(out).Encode(resp)
	}
	var current any
	for _, e := range resp.Settings {
		if e.Key == key {
			current = e.Value
			break
		}
	}
	if !online {
		fmt.Fprintf(out, "unset %s (default: %s; saved to %s; daemon is not running)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
		return nil
	}
	if len(resp.RestartRequired) > 0 {
		fmt.Fprintf(out, "unset %s (default: %s; saved to %s; restart crabbrod to apply)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
		return nil
	}
	fmt.Fprintf(out, "unset %s (now: %s; applied and saved to %s)\n", humanText(key), humanText(formatSettingValue(current)), humanText(resp.Path))
	return nil
}

func formatSettingValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []string:
		if len(x) == 0 {
			return "[]"
		}
		return strings.Join(x, ",")
	case []any:
		if len(x) == 0 {
			return "[]"
		}
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = fmt.Sprint(item)
		}
		return strings.Join(parts, ",")
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	default:
		return fmt.Sprint(x)
	}
}
