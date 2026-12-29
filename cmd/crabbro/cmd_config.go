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
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
)

const configUsage = `usage: crabbro config <subcommand> [options]

Daemon settings (~/.crabbro/config.yaml):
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
	return cmdConfigTo(cfg, args, os.Stdout)
}

func cmdConfigTo(cfg *clientConfig, args []string, out io.Writer) error {
	if len(args) < 1 {
		return fmt.Errorf("%s", configUsage)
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
		fmt.Fprintln(out, settings.Path(configStateDir(cfg)))
		return nil
	case "status":
		kind := strings.TrimPrefix(configKind(args[1:]), "&")
		path := "/v1/config/status"
		if kind != "" {
			path += "?" + kind
		}
		return printAPI(cfg, http.MethodGet, path, nil)
	case "validate":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config validate <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/validate?id="+args[1]+configKind(args[2:]), nil)
	case "commit":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config commit <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/commit?id="+args[1]+configKind(args[2:]), nil)
	case "discard":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config discard <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/discard?id="+args[1]+configKind(args[2:]), nil)
	case "draft":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config draft <file> [--gateway-plan|--gateway-route|--gateway-policies|--scope]")
		}
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(strings.TrimSuffix(fileBase(args[1]), ".draft"), ".yaml")
		kind := configKind(args[2:])
		if kind == "" {
			switch {
			case strings.Contains(args[1], "/gateway/plans/") || strings.Contains(args[1], "/plans/"):
				kind = "&kind=gateway-plan"
			case strings.Contains(args[1], "/gateway/routes/") || strings.Contains(args[1], "/routes/"):
				kind = "&kind=gateway-route"
			case id == "policies" && (strings.Contains(args[1], "/gateway/") || strings.HasSuffix(args[1], "policies.yaml")):
				kind = "&kind=gateway-policies"
			case strings.Contains(args[1], "/scope/"):
				kind = "&kind=scope"
			}
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/draft?id="+id+kind, bytes.NewReader(b))
	default:
		return fmt.Errorf("unknown config command %q\n%s", args[0], configUsage)
	}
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
	if cfg != nil && strings.TrimSpace(cfg.UDS) != "" {
		return filepath.Dir(expandPath(cfg.UDS))
	}
	return filepath.Dir(expandPath(shared.DefaultUDSPath))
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
	res := settings.Resolve(loaded, nil)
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
	if err := settings.SaveFile(stateDir, nextDoc); err != nil {
		return shared.SettingsPatchResponse{}, false, err
	}
	nextLoaded := loaded
	nextLoaded.File = nextDoc
	nextLoaded.FileExists = true
	res := settings.Resolve(nextLoaded, nil)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	resp, _, err := fetchSettingsOnlineOrOffline(cfg)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(resp)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tVALUE\tSOURCE\tAPPLY\tDESCRIPTION")
	for _, e := range resp.Settings {
		val := formatSettingValue(e.Value)
		if e.Source == settings.SourceFlag && e.Saved != nil {
			val += fmt.Sprintf(" (saved: %s)", formatSettingValue(e.Saved))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.Key, val, e.Source, e.ApplyMode, e.Description)
	}
	return tw.Flush()
}

func cmdConfigGet(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("config get", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := fs.Parse(rest); err != nil {
		return err
	}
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
			if *asJSON {
				return json.NewEncoder(out).Encode(e)
			}
			fmt.Fprintln(out, formatSettingValue(e.Value))
			return nil
		}
	}
	return fmt.Errorf("setting %q not found", key)
}

func cmdConfigSet(cfg *clientConfig, args []string, out io.Writer) error {
	var pos []string
	var flagArgs []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(pos) < 2 {
			flagArgs = append(flagArgs, a)
		} else if len(pos) < 2 {
			pos = append(pos, a)
		} else {
			flagArgs = append(flagArgs, a)
		}
	}
	fs := flag.NewFlagSet("config set", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 2 {
		return fmt.Errorf("usage: crabbro config set <key> <value> [--json]")
	}
	key, rawVal := strings.TrimSpace(pos[0]), pos[1]
	typedVal, err := settings.ParseCLIValue(key, rawVal)
	if err != nil {
		return err
	}
	resp, online, err := patchSettingsOnlineOrOffline(cfg, map[string]any{key: typedVal})
	if err != nil {
		return err
	}
	if *asJSON {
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
		fmt.Fprintf(out, "%s = %s (saved to %s; daemon is not running)\n", key, formatSettingValue(current), resp.Path)
		return nil
	}
	if len(resp.RestartRequired) > 0 {
		fmt.Fprintf(out, "%s = %s (saved to %s; restart crabbrod to apply)\n", key, formatSettingValue(current), resp.Path)
		return nil
	}
	fmt.Fprintf(out, "%s = %s (applied and saved to %s)\n", key, formatSettingValue(current), resp.Path)
	return nil
}

func cmdConfigUnset(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("config unset", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := fs.Parse(rest); err != nil {
		return err
	}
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
	if *asJSON {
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
		fmt.Fprintf(out, "unset %s (default: %s; saved to %s; daemon is not running)\n", key, formatSettingValue(current), resp.Path)
		return nil
	}
	if len(resp.RestartRequired) > 0 {
		fmt.Fprintf(out, "unset %s (default: %s; saved to %s; restart crabbrod to apply)\n", key, formatSettingValue(current), resp.Path)
		return nil
	}
	fmt.Fprintf(out, "unset %s (now: %s; applied and saved to %s)\n", key, formatSettingValue(current), resp.Path)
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
