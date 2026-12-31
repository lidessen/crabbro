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
	return cmdPluginToIO(cfg, args, cmdStdout(), cmdStderr())
}

func cmdPluginTo(cfg *clientConfig, args []string, out io.Writer) error {
	return cmdPluginToIO(cfg, args, out, cmdStderr())
}

const pluginUsage = `usage: crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>

Commands:
  plugin list [--format all|native|opencode] [--pretty]
  plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]
  plugin inspect <id> [--format native|opencode] [--pretty]
  plugin enable <id> [--format native|opencode] [--pretty]
  plugin disable <id> [--format native|opencode] [--pretty]
  plugin uninstall <id> [--format native|opencode] [--pretty] [--yes|-y] [--dry-run|-n] [--json]
  plugin tools <id>
  plugin invoke <plugin> <instance> <tool> --arguments <json>
  plugin instance <add|list|enable|disable|remove> ... [--yes|-y] [--dry-run|-n]
  plugin host`

func cmdPluginToIO(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>")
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
		pos, err := parsePositionals("plugin tools", "crabbro plugin tools <id>", args[1:], 1)
		if err != nil {
			return err
		}
		return printAPI(cfg, http.MethodGet, "/v1/plugins/"+pos[0]+"/tools", nil)
	case "invoke":
		return cmdPluginInvoke(cfg, args[1:])
	case "instance":
		return cmdPluginInstanceTo(cfg, args[1:], out)
	case "host":
		if err := parseNoArgs("plugin host", "crabbro plugin host", args[1:]); err != nil {
			return err
		}
		return printAPI(cfg, http.MethodGet, "/v1/plugins/host", nil)
	default:
		return unknownCommandError("plugin", args[0], []string{"install", "list", "inspect", "tools", "invoke", "enable", "disable", "uninstall", "instance", "host"})
	}
}

func parsePluginFlags(fs *flag.FlagSet, usage string, args []string, out io.Writer) (bool, error) {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, printErr := fmt.Fprintln(out, usage)
			return true, printErr
		}
		return false, flagUsageError(err)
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
		return "", usageErrorf("usage.invalid_value", "invalid --format %q: expected all, native, or opencode", raw)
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
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	usePretty := cfg.isPretty(*pretty)
	filter, err := pluginListFormatFilter(*formatFilter)
	if err != nil {
		return err
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	resp, err := c.ListUnifiedPlugins(context.Background(), filter)
	if err != nil {
		return err
	}
	if resp.Plugins == nil {
		resp.Plugins = []api.Plugin{}
	}
	if resp.Items == nil {
		resp.Items = []api.UnifiedPluginJSON{}
	}
	if !usePretty {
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
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	usePretty := cfg.isPretty(*pretty)
	filter := ""
	if flagVisited(fs, "format") {
		var err error
		filter, err = pluginFormatChoice(*formatFilter)
		if err != nil {
			return err
		}
	}
	id := strings.TrimSpace(fs.Arg(0))
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	resp, err := c.ListUnifiedPlugins(context.Background(), filter)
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
	if !usePretty {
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
		return "", usageErrorf("usage.invalid_value", "invalid --format %q: expected native or opencode", raw)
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
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	usePretty := cfg.isPretty(*pretty)
	iface, err := pluginFormatChoice(*formatFlag)
	if err != nil {
		return err
	}
	source := strings.TrimSpace(fs.Arg(0))
	if iface == api.PluginInterfaceOpenCode {
		heading := fmt.Sprintf("Access disclosure before installing OpenCode compatible plugin %q:", source)
		disclosureOut := errOut
		if usePretty {
			disclosureOut = out
		}
		if err := writeOpenCodeAccessDisclosure(disclosureOut, heading); err != nil {
			return fmt.Errorf("write OpenCode access disclosure: %w", err)
		}
		if !*trust {
			return errors.New("refusing to install an OpenCode compatible plugin without --trust: provider packages run third-party OpenCode plugin code and may access bound plan credentials; rerun with --trust only if you trust this source")
		}
		c, err := cfg.apiClient()
		if err != nil {
			return err
		}
		provider, err := c.InstallOpenCodeProvider(context.Background(), api.OpenCodeInstallRequest{
			Source: source,
			Trust:  *trust,
			Enable: enable,
		})
		if err != nil {
			return err
		}
		if usePretty {
			return writeOpenCodeProviderDetail(out, provider)
		}
		return encodeOpenCodeJSON(out, provider)
	}
	body, _ := json.Marshal(map[string]any{"path": source, "enable": *enable})
	raw, err := pluginRequestRaw(cfg, http.MethodPost, "/v1/plugins", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if usePretty {
		return writeIndentedRawJSON(out, raw)
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func pluginRequestRawContext(ctx context.Context, cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	resp, err := doRequestContext(ctx, cfg, method, path, body)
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

func pluginRequestRaw(cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	return pluginRequestRawContext(context.Background(), cfg, method, path, body)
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
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	usePretty := cfg.isPretty(*pretty)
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
		client, err := cfg.apiClient()
		if err != nil {
			return err
		}
		if enabled {
			err = client.EnableOpenCodeProvider(context.Background(), resolvedID)
		} else {
			err = client.DisableOpenCodeProvider(context.Background(), resolvedID)
		}
		if err != nil {
			return err
		}
		if usePretty {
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
	if usePretty {
		_, err = fmt.Fprintf(out, "id=%s enabled=%t\n", resolvedID, enabled)
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func pluginUninstallUnified(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro plugin uninstall <id> [--format native|opencode] [--pretty] [--yes|-y] [--dry-run|-n] [--json] [--json]"
	fs := flag.NewFlagSet("plugin uninstall", flag.ContinueOnError)
	formatFlag := fs.String("format", "", "Plugin format: native or opencode")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	opts := addDestructiveJSONFlags(fs)
	if helped, err := parsePluginFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	usePretty := cfg.isPretty(*pretty)
	if flagVisited(fs, "format") {
		if _, err := pluginFormatChoice(*formatFlag); err != nil {
			return err
		}
	}
	id := strings.TrimSpace(fs.Arg(0))
	asJSON := isJSONOutput(opts.JSON)
	// Resolve the real target before any dry-run/reporting so a dry run fails
	// on unknown or ambiguous ids exactly like the real mutation would.
	iface, resolvedID, err := resolvePluginMutationTarget(cfg, id, *formatFlag, "uninstall")
	if err != nil {
		return err
	}
	if opts.DryRun {
		if iface == api.PluginInterfaceOpenCode {
			c, err := cfg.apiClient()
			if err != nil {
				return err
			}
			if _, err := c.GetOpenCodeProvider(rootCtx, resolvedID); err != nil {
				return err
			}
		}
		return writeDryRunResult(out, asJSON, "uninstall_plugin", resolvedID, fmt.Sprintf("uninstall plugin %q", resolvedID))
	}
	if err := opts.requireConfirmation(fmt.Sprintf("uninstall plugin %q", resolvedID)); err != nil {
		return err
	}
	if iface == api.PluginInterfaceOpenCode {
		c, err := cfg.apiClient()
		if err != nil {
			return err
		}
		if _, err := c.GetOpenCodeProvider(rootCtx, resolvedID); err != nil {
			return err
		}
		if err := c.UninstallOpenCodeProvider(rootCtx, resolvedID); err != nil {
			return err
		}
		if asJSON {
			return writeSuccessJSON(out, "uninstall_plugin", resolvedID, map[string]any{"removed": resolvedID})
		}
		if usePretty {
			_, err := fmt.Fprintf(out, "removed=%s\n", resolvedID)
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"removed": resolvedID})
	}
	raw, err := pluginRequestRawContext(rootCtx, cfg, http.MethodDelete, "/v1/plugins/"+url.PathEscape(resolvedID), nil)
	if err != nil {
		return err
	}
	if asJSON {
		return writeSuccessJSON(out, "uninstall_plugin", resolvedID, httpJSONAny(raw))
	}
	if usePretty {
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
	c, err := cfg.apiClient()
	if err != nil {
		return "", "", err
	}
	resp, err := c.ListUnifiedPlugins(rootCtx, "")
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
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return usageErrorf("usage.missing_argument", "usage: crabbro plugin invoke <plugin> <instance> <tool> --arguments <json>")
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
	return cmdPluginInstanceTo(cfg, args, cmdStdout())
}

func cmdPluginInstanceTo(cfg *clientConfig, args []string, out io.Writer) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro plugin instance <add|list|enable|disable|remove>")
	}
	switch args[0] {
	case "list":
		pos, err := parsePositionals("plugin instance list", "crabbro plugin instance list <plugin>", args[1:], 1)
		if err != nil {
			return err
		}
		return printAPITo(rootCtx, cfg, http.MethodGet, "/v1/plugins/"+pos[0]+"/instances", nil, out)
	case "add":
		fs := flag.NewFlagSet("plugin instance add", flag.ContinueOnError)
		configPath := fs.String("config", "", "JSON config file")
		if err := parseFlags(fs, reorderFlags(fs, args[1:])); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return usageErrorf("usage.missing_argument", "usage: crabbro plugin instance add <plugin> <instance> [--config file]")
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
		return printAPITo(rootCtx, cfg, http.MethodPost, "/v1/plugins/"+fs.Arg(0)+"/instances", bytes.NewReader(body), out)
	case "enable", "disable":
		pos, err := parsePositionals("plugin instance "+args[0], "crabbro plugin instance "+args[0]+" <plugin> <instance>", args[1:], 2)
		if err != nil {
			return err
		}
		return printAPITo(rootCtx, cfg, http.MethodPost, "/v1/plugins/"+pos[0]+"/instances/"+pos[1]+"/"+args[0], nil, out)
	case "remove":
		fs := flag.NewFlagSet("plugin instance remove", flag.ContinueOnError)
		opts := addDestructiveJSONFlags(fs)
		if err := parseFlags(fs, reorderFlags(fs, args[1:])); err != nil {
			return err
		}
		if fs.NArg() != 2 || strings.TrimSpace(fs.Arg(0)) == "" || strings.TrimSpace(fs.Arg(1)) == "" {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro plugin instance remove <plugin> <instance> [--yes|-y] [--dry-run|-n] [--json]")
		}
		pluginID, instance := fs.Arg(0), fs.Arg(1)
		asJSON := isJSONOutput(opts.JSON)
		target := pluginID + "/" + instance
		action := fmt.Sprintf("remove instance %q from plugin %q", instance, pluginID)
		if opts.DryRun {
			if err := validatePluginInstanceTarget(rootCtx, cfg, pluginID, instance); err != nil {
				return err
			}
			return writeDryRunResult(out, asJSON, "remove_plugin_instance", target, action)
		}
		if err := opts.requireConfirmation(action); err != nil {
			return err
		}
		if err := validatePluginInstanceTarget(rootCtx, cfg, pluginID, instance); err != nil {
			return err
		}
		resp, err := doRequestContext(rootCtx, cfg, http.MethodDelete, "/v1/plugins/"+url.PathEscape(pluginID)+"/instances/"+url.PathEscape(instance), nil)
		if err != nil {
			return err
		}
		raw, readErr := readHTTPResponse(resp)
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
		}
		if asJSON {
			return writeSuccessJSON(out, "remove_plugin_instance", target, httpJSONAny(raw))
		}
		_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
		return err
	default:
		return unknownCommandError("instance", args[0], []string{"add", "list", "enable", "disable", "remove"})
	}
}
