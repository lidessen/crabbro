package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/lidessen/crabbro/pkg/api"
)

const (
	openCodeAccessAccount = "Crabbro supplies only the bound plan's OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro's OS user, so trusted provider code can also access files readable by that OS user"
	openCodeAccessRequest = "Full prompts, tool calls, and model responses for requests routed to plans using this provider"
	openCodeAccessNetwork = "Arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic)"
)

// writeOpenCodeAccessDisclosure prints the pre-install / pre-authorization
// access disclosure for OpenCode compatible plugins.
func writeOpenCodeAccessDisclosure(out io.Writer, heading string) error {
	if _, err := fmt.Fprintln(out, heading); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Accounts/Credentials: %s\n", openCodeAccessAccount); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  Request content: %s\n", openCodeAccessRequest); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "  Network: %s\n", openCodeAccessNetwork)
	return err
}

const openCodeUsage = `usage: crabbro opencode <install|list|inspect|enable|disable|uninstall|models|accounts>

Commands:
  opencode install <source> --trust [--enable=true] [--pretty]
  opencode list [--pretty]
  opencode inspect <id> [--pretty]
  opencode enable <id>
  opencode disable <id>
  opencode uninstall <id> [--yes|-y] [--dry-run|-n] [--json] [--pretty]
  opencode models <provider-or-id> [--plan <plan-id>] [--refresh] [--pretty]
  opencode accounts [--pretty]`

func cmdOpenCode(cfg *clientConfig, args []string) error {
	return cmdOpenCodeToIO(cfg, args, cmdStdout(), cmdStderr())
}

func cmdOpenCodeTo(cfg *clientConfig, args []string, out io.Writer) error {
	return cmdOpenCodeToIO(cfg, args, out, cmdStderr())
}

func cmdOpenCodeToIO(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return usageErrorf("usage.missing_argument", "usage: crabbro opencode <install|list|inspect|enable|disable|uninstall|models|accounts>")
	}
	switch args[0] {
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(out, openCodeUsage)
		return err
	case "install":
		return openCodeInstall(cfg, args[1:], out, errOut)
	case "list":
		return openCodeList(cfg, args[1:], out)
	case "inspect":
		return openCodeInspect(cfg, args[1:], out)
	case "enable", "disable":
		return openCodeSetEnabled(cfg, args[0], args[1:], out)
	case "uninstall":
		return openCodeUninstall(cfg, args[1:], out)
	case "models":
		return openCodeModels(cfg, args[1:], out)
	case "accounts":
		return openCodeAccounts(cfg, args[1:], out)
	default:
		return unknownCommandError("opencode", args[0], []string{"install", "list", "inspect", "enable", "disable", "uninstall", "models", "accounts"})
	}
}

func encodeOpenCodeJSON(out io.Writer, v any) error {
	return json.NewEncoder(out).Encode(v)
}

func parseOpenCodeFlags(fs *flag.FlagSet, usage string, args []string, out io.Writer) (bool, error) {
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

func openCodeInstall(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	const usage = "usage: crabbro opencode install <source> --trust [--enable=true] [--pretty]"
	fs := flag.NewFlagSet("opencode install", flag.ContinueOnError)
	trust := fs.Bool("trust", false, "Confirm trust in the provider package")
	enable := fs.Bool("enable", true, "Enable the provider after installation")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	source := strings.TrimSpace(fs.Arg(0))
	heading := fmt.Sprintf("Access disclosure before installing OpenCode compatible plugin %q:", source)
	disclosureOut := errOut
	if usePretty {
		disclosureOut = out
	}
	if err := writeOpenCodeAccessDisclosure(disclosureOut, heading); err != nil {
		return fmt.Errorf("write OpenCode access disclosure: %w", err)
	}
	if !*trust {
		return errors.New("refusing to install an OpenCode provider without --trust: provider packages run third-party OpenCode plugin code and may request OAuth access to your accounts; rerun with --trust only if you trust this source")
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

func openCodeList(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode list [--pretty]"
	fs := flag.NewFlagSet("opencode list", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 0 {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	providers, err := c.ListOpenCodeProviders(context.Background())
	if err != nil {
		return err
	}
	if usePretty {
		if len(providers) == 0 {
			_, err := fmt.Fprintln(out, "no OpenCode providers installed")
			return err
		}
		for _, p := range providers {
			if err := writeOpenCodeProviderLine(out, p); err != nil {
				return err
			}
		}
		return nil
	}
	if providers == nil {
		providers = []api.OpenCodeProviderJSON{}
	}
	return encodeOpenCodeJSON(out, api.OpenCodeProviderListResponse{Providers: providers})
}

func openCodeInspect(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode inspect <id> [--pretty]"
	fs := flag.NewFlagSet("opencode inspect", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	provider, err := c.GetOpenCodeProvider(context.Background(), fs.Arg(0))
	if err != nil {
		return err
	}
	if usePretty {
		return writeOpenCodeProviderDetail(out, provider)
	}
	return encodeOpenCodeJSON(out, provider)
}

func openCodeSetEnabled(cfg *clientConfig, action string, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode <enable|disable> <id>"
	fs := flag.NewFlagSet("opencode "+action, flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	id := fs.Arg(0)
	enabled := action == "enable"
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	if enabled {
		err = c.EnableOpenCodeProvider(context.Background(), id)
	} else {
		err = c.DisableOpenCodeProvider(context.Background(), id)
	}
	if err != nil {
		return err
	}
	if usePretty {
		_, err = fmt.Fprintf(out, "id=%s enabled=%t\n", id, enabled)
		return err
	}
	return encodeOpenCodeJSON(out, map[string]any{"id": id, "enabled": enabled})
}

func openCodeUninstall(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode uninstall <id> [--yes|-y] [--dry-run|-n] [--json] [--pretty]"
	fs := flag.NewFlagSet("opencode uninstall", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	opts := addDestructiveJSONFlags(fs)
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, printErr := fmt.Fprintln(out, usage)
			return printErr
		}
		return errors.New(usage)
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	id := fs.Arg(0)
	asJSON := isJSONOutput(opts.JSON)
	action := fmt.Sprintf("uninstall OpenCode provider %q", id)
	if opts.DryRun {
		c, err := cfg.apiClient()
		if err != nil {
			return err
		}
		if _, err := c.GetOpenCodeProvider(rootCtx, id); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "uninstall_opencode_provider", id, action)
	}
	if err := opts.requireConfirmation(action); err != nil {
		return err
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	if _, err := c.GetOpenCodeProvider(rootCtx, id); err != nil {
		return err
	}
	if err := c.UninstallOpenCodeProvider(rootCtx, id); err != nil {
		return err
	}
	if asJSON {
		return writeSuccessJSON(out, "uninstall_opencode_provider", id, map[string]any{"removed": id})
	}
	if usePretty {
		_, err := fmt.Fprintf(out, "removed=%s\n", id)
		return err
	}
	return encodeOpenCodeJSON(out, map[string]any{"removed": id})
}

func openCodeModels(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode models <provider-or-id> [--plan <plan-id>] [--refresh] [--pretty]"
	fs := flag.NewFlagSet("opencode models", flag.ContinueOnError)
	planID := fs.String("plan", "", "Gateway plan ID")
	refresh := fs.Bool("refresh", false, "Refresh the provider model catalog")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	resp, err := c.GetOpenCodeModels(context.Background(), fs.Arg(0), *planID, *refresh)
	if err != nil {
		return err
	}
	if resp.Models == nil {
		resp.Models = []string{}
	}
	if usePretty {
		if _, err := fmt.Fprintf(out, "providerId=%s planId=%s models=%d\n", resp.ProviderID, resp.PlanID, len(resp.Models)); err != nil {
			return err
		}
		for _, model := range resp.Models {
			if _, err := fmt.Fprintf(out, "  %s\n", model); err != nil {
				return err
			}
		}
		return nil
	}
	return encodeOpenCodeJSON(out, resp)
}

func openCodeAccounts(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "usage: crabbro opencode accounts [--pretty]"
	fs := flag.NewFlagSet("opencode accounts", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if helped, err := parseOpenCodeFlags(fs, usage, args, out); helped || err != nil {
		return err
	}
	usePretty := cfg.isPretty(*pretty)
	if fs.NArg() != 0 {
		return usageErrorf("usage.missing_argument", "%s", usage)
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	accounts, err := c.ListOpenCodeAccounts(context.Background())
	if err != nil {
		return err
	}
	if accounts == nil {
		accounts = []api.OpenCodeAccountStatusJSON{}
	}
	if usePretty {
		if len(accounts) == 0 {
			_, err := fmt.Fprintln(out, "no OpenCode accounts signed in")
			return err
		}
		for _, a := range accounts {
			if _, err := fmt.Fprintf(out, "planId=%s providerId=%s credentialRef=%s signedIn=%t",
				a.PlanID, a.ProviderID, a.CredentialRef, a.SignedIn); err != nil {
				return err
			}
			if a.AccountID != "" {
				fmt.Fprintf(out, " accountId=%s", a.AccountID)
			}
			if a.ExpiresAt != "" {
				fmt.Fprintf(out, " expiresAt=%s", a.ExpiresAt)
			}
			models := a.EligibleModels
			if len(models) == 0 {
				models = []string{"none"}
			}
			if _, err := fmt.Fprintf(out, " expired=%t eligibleModels=%s\n", a.Expired, strings.Join(models, ",")); err != nil {
				return err
			}
		}
		return nil
	}
	return encodeOpenCodeJSON(out, api.OpenCodeAccountListResponse{Accounts: accounts})
}

func writeOpenCodeProviderLine(out io.Writer, p api.OpenCodeProviderJSON) error {
	_, err := fmt.Fprintf(out, "id=%s providerId=%s package=%s version=%s source=%s trusted=%t enabled=%t displayName=%q baseUrl=%s models=%d authMethods=%d\n",
		p.ID, p.ProviderID, p.PackageName, p.Version, p.Source, p.Trusted, p.Enabled,
		p.DisplayName, p.BaseURL, len(p.Models), len(p.AuthMethods))
	return err
}

func writeOpenCodeProviderDetail(out io.Writer, p api.OpenCodeProviderJSON) error {
	if err := writeOpenCodeProviderLine(out, p); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "  installedAt=%s trustedAt=%s hasUsage=%t hasModelFilter=%t\n",
		p.InstalledAt, p.TrustedAt, p.HasUsage, p.HasModelFilter); err != nil {
		return err
	}
	for _, m := range p.AuthMethods {
		if _, err := fmt.Fprintf(out, "  auth[%d] type=%s label=%s\n", m.Index, m.Type, m.Label); err != nil {
			return err
		}
	}
	for _, m := range p.Models {
		if _, err := fmt.Fprintf(out, "  model %s name=%q contextWindow=%d maxOutputTokens=%d reasoning=%t toolCall=%t\n",
			m.ID, m.Name, m.ContextWindow, m.MaxOutputTokens, m.Reasoning, m.ToolCall); err != nil {
			return err
		}
	}
	return nil
}
