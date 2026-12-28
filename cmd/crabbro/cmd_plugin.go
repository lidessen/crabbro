package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/lidessen/crabbro/pkg/api"
)

func cmdPlugin(cfg *clientConfig, args []string) error {
	return cmdPluginToIO(cfg, args, os.Stdout, os.Stderr)
}

func cmdPluginTo(cfg *clientConfig, args []string, out io.Writer) error {
	return cmdPluginToIO(cfg, args, out, os.Stderr)
}

const pluginUsage = `usage: crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>

Commands:
  plugin list [--format all|native|opencode] [--pretty]
  plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]
  plugin inspect <id> [--format native|opencode] [--pretty]
  plugin enable <id> [--format native|opencode] [--pretty]
  plugin disable <id> [--format native|opencode] [--pretty]
  plugin uninstall <id> [--format native|opencode] [--pretty]
  plugin tools <id>
  plugin invoke <plugin> <instance> <tool> --arguments <json>
  plugin instance <add|list|enable|disable|remove> ...
  plugin host`

func cmdPluginToIO(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>")
	}
	switch args[0] {
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(out, pluginUsage)
		return err
	case "list":
		return pluginListUnified(cfg, args[1:], out)
	case "install":
		return pluginInstallUnified(cfg, args[1:], out, errOut)
	case "inspect":
		return pluginInspectUnified(cfg, args[1:], out)
	case "enable", "disable":
		return pluginSetEnabledUnified(cfg, args[0], args[1:], out)
	case "uninstall":
		return pluginUninstallUnified(cfg, args[1:], out)
	case "tools":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro plugin tools <id>")
		}
		return printAPI(cfg, http.MethodGet, "/v1/plugins/"+args[1]+"/tools", nil)
	case "invoke":
		return cmdPluginInvoke(cfg, args[1:])
	case "instance":
		return cmdPluginInstance(cfg, args[1:])
	case "host":
		return printAPI(cfg, http.MethodGet, "/v1/plugins/host", nil)
	default:
		return fmt.Errorf("unknown plugin command: %s", args[0])
	}
}

func parsePluginFlags(fs *flag.FlagSet, usage string, args []string, out io.Writer) (bool, error) {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, printErr := fmt.Fprintln(out, usage)
			return true, printErr
		}
		return false, errors.New(usage)
	}
	return false, nil
}

func flagVisited(fs *flag.FlagSet, name string) bool {
	visited := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			visited = true
		}
	})
	return visited
}

func pluginListFormatFilter(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "", nil
	case "native":
		return api.PluginInterfaceNative, nil
	case "opencode":
		return api.PluginInterfaceOpenCode, nil
	default:
		return "", fmt.Errorf("invalid --format %q: expected all, native, or opencode", raw)
	}
}

func pluginListUnified(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro plugin list [--format all|native|opencode] [--pretty]"
	fs := flag.NewFlagSet("plugin list", flag.ContinueOnError)
	formatFilter := fs.String("format", "all", "Filter by format: all, native, or opencode")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(usage)
	}
	filter, err := pluginListFormatFilter(*formatFilter)
	if err != nil {
		return err
	}
	resp, err := cfg.apiClient().ListUnifiedPlugins(context.Background(), filter)
	if err != nil {
		return err
	}
	if resp.Plugins == nil {
		resp.Plugins = []api.Plugin{}
	}
	if resp.Items == nil {
		resp.Items = []api.UnifiedPluginJSON{}
	}
	if !*pretty {
		return json.NewEncoder(out).Encode(resp)
	}
	return writeUnifiedPluginList(out, resp.Items)
}

func writeUnifiedPluginList(out io.Writer, items []api.UnifiedPluginJSON) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(out, "no plugins installed")
		return err
	}
	for i, item := range items {
		if i > 0 {
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
		if err := writeUnifiedPluginSummary(out, item); err != nil {
			return err
		}
	}
	return nil
}

func formatPluginSource(source api.PluginSourceJSON) string {
	raw := source.Raw
	if strings.TrimSpace(raw) == "" {
		raw = "none"
	}
	return fmt.Sprintf("%s (%s)", source.Label, raw)
}

func formatPluginPermissions(perms []string) string {
	if len(perms) == 0 {
		return "none"
	}
	return strings.Join(perms, ", ")
}

func writeUnifiedPluginSummary(out io.Writer, item api.UnifiedPluginJSON) error {
	if _, err := fmt.Fprintf(out, "ID: %s\n", item.Key); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Name: %s\n", item.Name); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Version: %s\n", item.Version); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Enabled: %t\n", item.Enabled); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Format: %s\n", item.InterfaceLabel); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Source: %s\n", formatPluginSource(item.Source)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Trust: %s; %s\n", item.Trust.Label, item.Trust.Detail); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Access: %s\n", item.Access.Summary); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Account: %s\n", item.Access.AccountAccess); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Requests: %s\n", item.Access.RequestContentAccess); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Network: %s\n", item.Access.NetworkAccess); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "  Permissions: %s\n", formatPluginPermissions(item.Access.Permissions))
	return err
}

func writeUnifiedPluginDetail(out io.Writer, item api.UnifiedPluginJSON) error {
	if _, err := fmt.Fprintf(out, "ID: %s\n", item.Key); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Name: %s\n", item.Name); err != nil {
		return err
	}
	if item.Subtitle != "" {
		if _, err := fmt.Fprintf(out, "Subtitle: %s\n", item.Subtitle); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "Version: %s\n", item.Version); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Enabled: %t\n", item.Enabled); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Format: %s\n", item.InterfaceLabel); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "Source:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Kind: %s\n", item.Source.Kind); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Label: %s\n", item.Source.Label); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Raw: %s\n", item.Source.Raw); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "Trust:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Status: %s\n", item.Trust.Status); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Label: %s\n", item.Trust.Label); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Detail: %s\n", item.Trust.Detail); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  ExplicitTrustRequired: %t\n", item.Trust.ExplicitTrustRequired); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Trusted: %t\n", item.Trust.Trusted); err != nil {
		return err
	}
	if item.Trust.TrustedAt != "" {
		if _, err := fmt.Fprintf(out, "  TrustedAt: %s\n", item.Trust.TrustedAt); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "Access:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Summary: %s\n", item.Access.Summary); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Permissions: %s\n", formatPluginPermissions(item.Access.Permissions)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Account: %s\n", item.Access.AccountAccess); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Requests: %s\n", item.Access.RequestContentAccess); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "  Network: %s\n", item.Access.NetworkAccess)
	return err
}

func matchUnifiedPlugins(items []api.UnifiedPluginJSON, id string) []api.UnifiedPluginJSON {
	matches := make([]api.UnifiedPluginJSON, 0, 1)
	for _, item := range items {
		if item.Key == id || item.ID == id {
			matches = append(matches, item)
		}
	}
	return matches
}

func ambiguousPluginError(id, action string) error {
	return fmt.Errorf("plugin %q is ambiguous across formats (native and opencode); pass --format native or --format opencode to %s it", id, action)
}

func pluginInspectUnified(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro plugin inspect <id> [--format native|opencode] [--pretty]"
	fs := flag.NewFlagSet("plugin inspect", flag.ContinueOnError)
	formatFilter := fs.String("format", "", "Plugin format to inspect: native or opencode")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New(usage)
	}
	filter := ""
	if flagVisited(fs, "format") {
		var err error
		filter, err = pluginFormatChoice(*formatFilter)
		if err != nil {
			return err
		}
	}
	id := strings.TrimSpace(fs.Arg(0))
	resp, err := cfg.apiClient().ListUnifiedPlugins(context.Background(), filter)
	if err != nil {
		return err
	}
	matches := matchUnifiedPlugins(resp.Items, id)
	if len(matches) == 0 {
		if filter != "" {
			return fmt.Errorf("plugin %q not found for format %s", id, filter)
		}
		return fmt.Errorf("plugin %q not found", id)
	}
	if len(matches) > 1 {
		return ambiguousPluginError(id, "inspect")
	}
	item := matches[0]
	if !*pretty {
		return json.NewEncoder(out).Encode(item)
	}
	return writeUnifiedPluginDetail(out, item)
}

func pluginFormatChoice(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "native":
		return api.PluginInterfaceNative, nil
	case "opencode":
		return api.PluginInterfaceOpenCode, nil
	default:
		return "", fmt.Errorf("invalid --format %q: expected native or opencode", raw)
	}
}

func pluginInstallUnified(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	const usage = "usage: crabbro plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]"
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	formatFlag := fs.String("format", "native", "Plugin format: native or opencode")
	trust := fs.Bool("trust", false, "Confirm trust in an OpenCode compatible provider package")
	enable := fs.Bool("enable", true, "Enable the package")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New(usage)
	}
	iface, err := pluginFormatChoice(*formatFlag)
	if err != nil {
		return err
	}
	source := strings.TrimSpace(fs.Arg(0))
	if iface == api.PluginInterfaceOpenCode {
		heading := fmt.Sprintf("Access disclosure before installing OpenCode compatible plugin %q:", source)
		disclosureOut := errOut
		if *pretty {
			disclosureOut = out
		}
		if err := writeOpenCodeAccessDisclosure(disclosureOut, heading); err != nil {
			return fmt.Errorf("write OpenCode access disclosure: %w", err)
		}
		if !*trust {
			return errors.New("refusing to install an OpenCode compatible plugin without --trust: provider packages run third-party OpenCode plugin code and may access bound plan credentials; rerun with --trust only if you trust this source")
		}
		provider, err := cfg.apiClient().InstallOpenCodeProvider(context.Background(), api.OpenCodeInstallRequest{
			Source: source,
			Trust:  *trust,
			Enable: enable,
		})
		if err != nil {
			return err
		}
		if *pretty {
			return writeOpenCodeProviderDetail(out, provider)
		}
		return encodeOpenCodeJSON(out, provider)
	}
	body, _ := json.Marshal(map[string]any{"path": source, "enable": *enable})
	raw, err := pluginRequestRaw(cfg, http.MethodPost, "/v1/plugins", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if *pretty {
		return writeIndentedRawJSON(out, raw)
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func pluginRequestRaw(cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	resp, err := doRequest(cfg, method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		message := strings.TrimSpace(string(raw))
		if message == "" {
			message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(message)
	}
	return raw, nil
}

func writeIndentedRawJSON(out io.Writer, raw []byte) error {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, bytes.TrimSpace(raw), "", "  "); err != nil {
		_, writeErr := fmt.Fprintln(out, strings.TrimSpace(string(raw)))
		return writeErr
	}
	_, err := fmt.Fprintln(out, pretty.String())
	return err
}

func pluginSetEnabledUnified(cfg *clientConfig, action string, args []string, out io.Writer) error {
	usage := fmt.Sprintf("usage: crabbro plugin %s <id> [--format native|opencode] [--pretty]", action)
	fs := flag.NewFlagSet("plugin "+action, flag.ContinueOnError)
	formatFlag := fs.String("format", "", "Plugin format: native or opencode")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New(usage)
	}
	if flagVisited(fs, "format") {
		if _, err := pluginFormatChoice(*formatFlag); err != nil {
			return err
		}
	}
	id := strings.TrimSpace(fs.Arg(0))
	iface, resolvedID, err := resolvePluginMutationTarget(cfg, id, *formatFlag, action)
	if err != nil {
		return err
	}
	enabled := action == "enable"
	if iface == api.PluginInterfaceOpenCode {
		client := cfg.apiClient()
		if enabled {
			err = client.EnableOpenCodeProvider(context.Background(), resolvedID)
		} else {
			err = client.DisableOpenCodeProvider(context.Background(), resolvedID)
		}
		if err != nil {
			return err
		}
		if *pretty {
			_, err = fmt.Fprintf(out, "id=%s enabled=%t\n", resolvedID, enabled)
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"id": resolvedID, "enabled": enabled})
	}
	path := "/v1/plugins/" + url.PathEscape(resolvedID) + "/" + action
	raw, err := pluginRequestRaw(cfg, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	if *pretty {
		_, err = fmt.Fprintf(out, "id=%s enabled=%t\n", resolvedID, enabled)
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func pluginUninstallUnified(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro plugin uninstall <id> [--format native|opencode] [--pretty]"
	fs := flag.NewFlagSet("plugin uninstall", flag.ContinueOnError)
	formatFlag := fs.String("format", "", "Plugin format: native or opencode")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New(usage)
	}
	if flagVisited(fs, "format") {
		if _, err := pluginFormatChoice(*formatFlag); err != nil {
			return err
		}
	}
	id := strings.TrimSpace(fs.Arg(0))
	iface, resolvedID, err := resolvePluginMutationTarget(cfg, id, *formatFlag, "uninstall")
	if err != nil {
		return err
	}
	if iface == api.PluginInterfaceOpenCode {
		if err := cfg.apiClient().UninstallOpenCodeProvider(context.Background(), resolvedID); err != nil {
			return err
		}
		if *pretty {
			_, err := fmt.Fprintf(out, "removed=%s\n", resolvedID)
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"removed": resolvedID})
	}
	raw, err := pluginRequestRaw(cfg, http.MethodDelete, "/v1/plugins/"+url.PathEscape(resolvedID), nil)
	if err != nil {
		return err
	}
	if *pretty {
		_, err = fmt.Fprintf(out, "removed=%s\n", resolvedID)
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func resolvePluginMutationTarget(cfg *clientConfig, id, formatRaw, action string) (string, string, error) {
	if strings.TrimSpace(formatRaw) != "" {
		filter, err := pluginFormatChoice(formatRaw)
		if err != nil {
			return "", "", err
		}
		resolvedID := id
		prefix := filter + ":"
		if strings.HasPrefix(resolvedID, prefix) {
			resolvedID = strings.TrimPrefix(resolvedID, prefix)
		}
		if resolvedID == "" {
			return "", "", fmt.Errorf("plugin id is required")
		}
		return filter, resolvedID, nil
	}
	resp, err := cfg.apiClient().ListUnifiedPlugins(context.Background(), "")
	if err != nil {
		return "", "", err
	}
	matches := matchUnifiedPlugins(resp.Items, id)
	if len(matches) == 0 {
		return "", "", fmt.Errorf("plugin %q not found", id)
	}
	if len(matches) > 1 {
		return "", "", ambiguousPluginError(id, action)
	}
	item := matches[0]
	return item.Interface, item.ID, nil
}

func cmdPluginInvoke(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("plugin invoke", flag.ContinueOnError)
	raw := fs.String("arguments", "{}", "JSON arguments")
	fs.Parse(args)
	if fs.NArg() < 3 {
		return fmt.Errorf("usage: crabbro plugin invoke <plugin> <instance> <tool> --arguments <json>")
	}
	var arguments map[string]any
	if err := json.Unmarshal([]byte(*raw), &arguments); err != nil {
		return fmt.Errorf("arguments must be JSON")
	}
	body, _ := json.Marshal(map[string]any{"arguments": arguments})
	path := fmt.Sprintf("/v1/plugins/%s/instances/%s/tools/%s", fs.Arg(0), fs.Arg(1), fs.Arg(2))
	return printAPI(cfg, http.MethodPost, path, bytes.NewReader(body))
}

func cmdPluginInstance(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: crabbro plugin instance <add|list|remove>")
	}
	switch args[0] {
	case "list":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro plugin instance list <plugin>")
		}
		return printAPI(cfg, http.MethodGet, "/v1/plugins/"+args[1]+"/instances", nil)
	case "add":
		fs := flag.NewFlagSet("plugin instance add", flag.ContinueOnError)
		configPath := fs.String("config", "", "JSON config file")
		fs.Parse(args[1:])
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: crabbro plugin instance add <plugin> <instance> [--config file]")
		}
		cfgObj := map[string]any{}
		if *configPath != "" {
			b, err := os.ReadFile(*configPath)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &cfgObj); err != nil {
				return fmt.Errorf("config must be JSON")
			}
		}
		body, _ := json.Marshal(map[string]any{"name": fs.Arg(1), "config": cfgObj})
		return printAPI(cfg, http.MethodPost, "/v1/plugins/"+fs.Arg(0)+"/instances", bytes.NewReader(body))
	case "enable", "disable":
		if len(args) < 3 {
			return fmt.Errorf("usage: crabbro plugin instance %s <plugin> <instance>", args[0])
		}
		return printAPI(cfg, http.MethodPost, "/v1/plugins/"+args[1]+"/instances/"+args[2]+"/"+args[0], nil)
	case "remove":
		if len(args) < 3 {
			return fmt.Errorf("usage: crabbro plugin instance remove <plugin> <instance>")
		}
		return printAPI(cfg, http.MethodDelete, "/v1/plugins/"+args[1]+"/instances/"+args[2], nil)
	default:
		return fmt.Errorf("unknown instance command: %s", args[0])
	}
}

func cmdConfig(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: crabbro config <status|draft|validate|commit|discard>")
	}
	switch args[0] {
	case "status":
		kind := strings.TrimPrefix(configKind(args[1:]), "&")
		path := "/v1/config/status"
		if kind != "" {
			path += "?" + kind
		}
		return printAPI(cfg, http.MethodGet, path, nil)
	case "validate":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config validate <id> [--gateway-plan|--gateway-route|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/validate?id="+args[1]+configKind(args[2:]), nil)
	case "commit":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config commit <id> [--gateway-plan|--gateway-route|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/commit?id="+args[1]+configKind(args[2:]), nil)
	case "discard":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config discard <id> [--gateway-plan|--gateway-route|--scope]")
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/discard?id="+args[1]+configKind(args[2:]), nil)
	case "draft":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro config draft <file> [--gateway-plan|--gateway-route|--scope]")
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
			case strings.Contains(args[1], "/scope/"):
				kind = "&kind=scope"
			}
		}
		return printAPI(cfg, http.MethodPost, "/v1/config/draft?id="+id+kind, bytes.NewReader(b))
	default:
		return fmt.Errorf("unknown config command: %s", args[0])
	}
}

func configKind(args []string) string {
	for _, a := range args {
		switch a {
		case "--gateway-plan":
			return "&kind=gateway-plan"
		case "--gateway-route":
			return "&kind=gateway-route"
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
