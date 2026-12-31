package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/lidessen/crabbro/internal/claudecfg"
	"github.com/lidessen/crabbro/internal/shared"
)

// cmdMITM dispatches mitm subcommands.
func cmdMITM(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro mitm <command> [options]\n\nCommands: enable, disable, status, cert, install-ca, uninstall-ca, setup-claude, allow, deny")
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "setup-claude":
		if err := parseNoArgs("mitm setup-claude", "crabbro mitm setup-claude", subArgs); err != nil {
			return err
		}
		c, err := cfg.apiClient()
		if err != nil {
			return err
		}
		if err := claudecfg.Setup(context.Background(), c); err != nil {
			return err
		}
		if cfg.isJSON(false) {
			fmt.Fprintln(cmdStdout(), `{"configured":true}`)
		} else {
			fmt.Fprintln(cmdStdout(), "Claude Code proxy, Worker model, and separate Auto mode classifier requests configured. Restart Claude Code to apply.")
		}
		return nil
	case "enable":
		return cmdMITMEnable(cfg, subArgs)
	case "disable":
		return cmdMITMDisable(cfg, subArgs)
	case "status":
		return cmdMITMStatus(cfg, subArgs)
	case "cert":
		return cmdMITMCert(cfg, subArgs)
	case "install-ca":
		return cmdMITMInstallCA(cfg, subArgs)
	case "uninstall-ca":
		return cmdMITMUninstallCA(cfg, subArgs)
	case "allow":
		return cmdMITMAllowDeny(cfg, "allow", subArgs)
	case "deny":
		return cmdMITMAllowDeny(cfg, "deny", subArgs)
	default:
		return unknownCommandError("mitm", sub, []string{"enable", "disable", "status", "cert", "install-ca", "uninstall-ca", "setup-claude", "allow", "deny"})
	}
}

// defaultCertPath returns the default path to the root CA PEM file.
func defaultCertPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "~/.crabbro/certs/rootCA.pem"
	}
	return filepath.Join(home, ".crabbro", "certs", "rootCA.pem")
}

// caCertDir returns the directory where the root CA cert is stored.
func caCertDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "~/.crabbro/certs"
	}
	return filepath.Join(home, ".crabbro", "certs")
}

// confirm asks for confirmation with No selected by default. It prompts on
// /dev/tty when human interaction is allowed and fails closed otherwise.
func confirm(prompt string) bool {
	ok, err := confirmInteractive(rootCtx, prompt)
	return err == nil && ok
}

// Test seams for OS-specific trust-store commands and elevation checks.
var (
	mitmGOOS             = runtime.GOOS
	mitmEUID             = os.Geteuid
	mitmLookPath         = exec.LookPath
	mitmRunSystemCommand = func(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		return cmd.Run()
	}
)

// osInstallCertCommand returns the OS-specific command to install a root CA.
func osInstallCertCommand(certPath string) (string, []string) {
	switch mitmGOOS {
	case "darwin":
		return "security", []string{"add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", certPath}
	case "linux":
		return "sudo", []string{"-n", "sh", "-c",
			fmt.Sprintf("cp %s /usr/local/share/ca-certificates/crabbro-root.crt && update-ca-certificates", certPath)}
	default:
		return "", nil
	}
}

// osUninstallCertCommand returns the OS-specific command to remove a root CA.
func osUninstallCertCommand(certPath string) (string, []string) {
	switch mitmGOOS {
	case "darwin":
		return "security", []string{"remove-trusted-cert", "-d", certPath}
	case "linux":
		return "sudo", []string{"-n", "sh", "-c",
			fmt.Sprintf("rm -f %s && update-ca-certificates", certPath)}
	default:
		return "", nil
	}
}

func mitmManualCommand(cmdName string, cmdArgs []string) string {
	return strings.TrimSpace(cmdName + " " + strings.Join(cmdArgs, " "))
}

func validateMITMCACommand(cmdName string, cmdArgs []string, action, certPath string) error {
	if cmdName == "" {
		return fmt.Errorf("unsupported platform: %s\n\nInstall or remove the certificate manually:\n  %s", mitmGOOS, certPath)
	}
	if _, err := mitmLookPath(cmdName); err != nil {
		return fmt.Errorf("%s requires %q on PATH: %w\n\nRun manually:\n  %s", action, cmdName, err, mitmManualCommand(cmdName, cmdArgs))
	}
	return nil
}

func requireMITMSystemAuthorization(action, cmdName string, cmdArgs []string) error {
	if nonInteractiveReason(false) == "" || mitmEUID() == 0 {
		return nil
	}
	return fmt.Errorf("%s requires interactive OS authorization; run from an interactive terminal, run as root, or run manually:\n  %s", action, mitmManualCommand(cmdName, cmdArgs))
}

func mitmStatusOut(asJSON bool, out, errOut io.Writer) io.Writer {
	if asJSON {
		return errOut
	}
	return out
}

// cmdMITMInstallCA installs the root CA into the system trust store.
func cmdMITMInstallCA(cfg *clientConfig, args []string) error {
	return cmdMITMInstallCATo(cfg, args, cmdStdout(), cmdStderr())
}

func cmdMITMInstallCATo(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("mitm install-ca", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro mitm install-ca [--yes|-y] [--dry-run|-n]")
	}
	certPath := defaultCertPath()
	cmdName, cmdArgs := osInstallCertCommand(certPath)
	actionPhrase := "install the root CA certificate into the system trust store"
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if cmdName == "" {
			return validateMITMCACommand(cmdName, cmdArgs, "install", certPath)
		}
		if err := validateMITMCACommand(cmdName, cmdArgs, actionPhrase, certPath); err != nil {
			return err
		}
		certPresent := true
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			certPresent = false
		}
		if asJSON {
			return writeJSONEnvelope(out, map[string]any{
				"ok": true, "dryRun": true, "action": "install_ca", "target": certPath,
				"certPresent": certPresent, "command": append([]string{cmdName}, cmdArgs...),
			})
		}
		if !certPresent {
			fmt.Fprintf(out, "dry-run: would download the root CA certificate to %s\n", certPath)
		}
		fmt.Fprintf(out, "dry-run: would %s (%s)\n", actionPhrase, certPath)
		fmt.Fprintf(out, "dry-run: would run: %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return nil
	}
	if err := opts.requireConfirmation(actionPhrase); err != nil {
		return err
	}
	if cmdName == "" {
		return validateMITMCACommand(cmdName, cmdArgs, "install", certPath)
	}
	if err := validateMITMCACommand(cmdName, cmdArgs, actionPhrase, certPath); err != nil {
		return err
	}
	if err := requireMITMSystemAuthorization(actionPhrase, cmdName, cmdArgs); err != nil {
		return err
	}
	statusOut := mitmStatusOut(asJSON, out, errOut)

	// Check if the cert file exists locally. If not, try to download from daemon.
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		fmt.Fprintf(statusOut, "CA certificate not found at %s\n", certPath)
		fmt.Fprintln(statusOut, "Attempting to download from daemon...")

		if err := os.MkdirAll(caCertDir(), 0755); err != nil {
			return fmt.Errorf("creating cert directory: %w", err)
		}
		resp, err := doRequestContext(rootCtx, cfg, http.MethodGet, "/v1/mitm/cert", nil)
		if err != nil {
			return fmt.Errorf("cannot reach daemon to download certificate: %w\n\nStart the daemon with --mitm first, or place the certificate at %s", err, certPath)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("daemon returned %d: cannot download certificate\n\nStart the daemon with --mitm first, or place the certificate at %s", resp.StatusCode, certPath)
		}
		certPEM, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("reading certificate: %w", err)
		}
		if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
			return fmt.Errorf("writing certificate to %s: %w", certPath, err)
		}
		fmt.Fprintf(statusOut, "Certificate saved to %s\n", certPath)
	} else if err != nil {
		return fmt.Errorf("checking certificate at %s: %w", certPath, err)
	} else {
		fmt.Fprintf(statusOut, "Certificate found at %s\n", certPath)
	}

	fmt.Fprintln(statusOut)
	fmt.Fprintln(statusOut, "The following command will modify your system trust store:")
	fmt.Fprintf(statusOut, "  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
	fmt.Fprintln(statusOut)
	fmt.Fprintln(statusOut, "WARNING: Installing a custom root CA authorizes the crabbro proxy to")
	fmt.Fprintln(statusOut, "decrypt HTTPS traffic. Only proceed if you understand the security")
	fmt.Fprintln(statusOut, "implications.")

	commandOut := statusOut
	if err := mitmRunSystemCommand(rootCtx, cmdName, cmdArgs, commandOut, errOut); err != nil {
		return fmt.Errorf("install root CA command failed: %w\n\nTo install manually, run:\n  %s", err, mitmManualCommand(cmdName, cmdArgs))
	}

	notified := false
	resp, err := doRequestContext(rootCtx, cfg, http.MethodPost, "/v1/mitm/cert-installed", strings.NewReader(`{"installed":true}`))
	if err != nil {
		fmt.Fprintf(errOut, "Warning: could not notify daemon: %v\n", err)
	} else {
		resp.Body.Close()
		notified = true
	}
	if asJSON {
		return writeSuccessJSON(out, "install_ca", certPath, map[string]any{"installed": true, "notified": notified})
	}
	fmt.Fprintln(out, "Root CA certificate installed successfully.")
	return nil
}

// cmdMITMUninstallCA removes the root CA from the system trust store.
func cmdMITMUninstallCA(cfg *clientConfig, args []string) error {
	return cmdMITMUninstallCATo(cfg, args, cmdStdout(), cmdStderr())
}

func cmdMITMUninstallCATo(cfg *clientConfig, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("mitm uninstall-ca", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro mitm uninstall-ca [--yes|-y] [--dry-run|-n]")
	}
	certPath := defaultCertPath()
	cmdName, cmdArgs := osUninstallCertCommand(certPath)
	actionPhrase := "remove the root CA certificate from the system trust store"
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if cmdName == "" {
			return validateMITMCACommand(cmdName, cmdArgs, "remove", certPath)
		}
		if err := validateMITMCACommand(cmdName, cmdArgs, actionPhrase, certPath); err != nil {
			return err
		}
		certPresent := true
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			certPresent = false
		}
		if asJSON {
			return writeJSONEnvelope(out, map[string]any{
				"ok": true, "dryRun": true, "action": "uninstall_ca", "target": certPath,
				"certPresent": certPresent, "command": append([]string{cmdName}, cmdArgs...),
			})
		}
		if !certPresent {
			fmt.Fprintf(out, "dry-run: note: CA certificate is not present at %s\n", certPath)
		}
		fmt.Fprintf(out, "dry-run: would %s (%s)\n", actionPhrase, certPath)
		fmt.Fprintf(out, "dry-run: would run: %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return nil
	}
	if err := opts.requireConfirmation(actionPhrase); err != nil {
		return err
	}
	if cmdName == "" {
		return validateMITMCACommand(cmdName, cmdArgs, "remove", certPath)
	}
	if err := validateMITMCACommand(cmdName, cmdArgs, actionPhrase, certPath); err != nil {
		return err
	}
	if err := requireMITMSystemAuthorization(actionPhrase, cmdName, cmdArgs); err != nil {
		return err
	}
	statusOut := mitmStatusOut(asJSON, out, errOut)
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		fmt.Fprintf(statusOut, "CA certificate not found at %s. Attempting uninstall anyway.\n", certPath)
	} else if err != nil {
		return fmt.Errorf("checking certificate at %s: %w", certPath, err)
	}

	fmt.Fprintln(statusOut)
	fmt.Fprintln(statusOut, "The following command will modify your system trust store:")
	fmt.Fprintf(statusOut, "  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
	fmt.Fprintln(statusOut)
	fmt.Fprintln(statusOut, "WARNING: The crabbro proxy will no longer be able to decrypt HTTPS")
	fmt.Fprintln(statusOut, "traffic without browser certificate warnings.")

	commandOut := statusOut
	if err := mitmRunSystemCommand(rootCtx, cmdName, cmdArgs, commandOut, errOut); err != nil {
		return fmt.Errorf("uninstall root CA command failed: %w\n\nTo uninstall manually, run:\n  %s", err, mitmManualCommand(cmdName, cmdArgs))
	}

	notified := false
	resp, err := doRequestContext(rootCtx, cfg, http.MethodPost, "/v1/mitm/cert-installed", strings.NewReader(`{"installed":false}`))
	if err != nil {
		fmt.Fprintf(errOut, "Warning: could not notify daemon: %v\n", err)
	} else {
		resp.Body.Close()
		notified = true
	}
	if asJSON {
		return writeSuccessJSON(out, "uninstall_ca", certPath, map[string]any{"installed": false, "notified": notified})
	}
	fmt.Fprintln(out, "Root CA certificate uninstalled successfully.")
	return nil
}

// ---------------------------------------------------------------------------
// Original MITM commands (Milestone 3)
// ---------------------------------------------------------------------------

func cmdMITMEnable(cfg *clientConfig, args []string) error {
	if err := parseNoArgs("mitm enable", "crabbro mitm enable", args); err != nil {
		return err
	}
	resp, err := doRequest(cfg, http.MethodPost, "/v1/mitm/enable", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}
	if cfg.isJSON(false) {
		fmt.Fprintln(cmdStdout(), `{"enabled":true}`)
	} else {
		fmt.Fprintln(cmdStdout(), "MITM enabled")
	}
	return nil
}

func cmdMITMDisable(cfg *clientConfig, args []string) error {
	if err := parseNoArgs("mitm disable", "crabbro mitm disable", args); err != nil {
		return err
	}
	resp, err := doRequest(cfg, http.MethodPost, "/v1/mitm/disable", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}
	if cfg.isJSON(false) {
		fmt.Fprintln(cmdStdout(), `{"enabled":false}`)
	} else {
		fmt.Fprintln(cmdStdout(), "MITM disabled")
	}
	return nil
}

func cmdMITMStatus(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("mitm status", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro mitm status [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)

	resp, err := doRequest(cfg, http.MethodGet, "/v1/mitm/status", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if usePretty {
		var status shared.MITMStatusResponse
		if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		fmt.Fprintf(cmdStdout(), "Enabled:       %t\n", status.Enabled)
		fmt.Fprintf(cmdStdout(), "Cert Installed: %t\n", status.CertInstalled)
		fmt.Fprintf(cmdStdout(), "Allow Patterns: %s\n", formatPatterns(status.AllowPatterns))
		fmt.Fprintf(cmdStdout(), "Deny Patterns:  %s\n", formatPatterns(status.DenyPatterns))
	} else {
		io.Copy(cmdStdout(), resp.Body)
		fmt.Fprintln(cmdStdout())
	}
	return nil
}

func cmdMITMCert(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("mitm cert", flag.ContinueOnError)
	outputPath := fs.String("output", "", "Write the root CA certificate to a file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro mitm cert [--output <file>]")
	}

	resp, err := doRequest(cfg, http.MethodGet, "/v1/mitm/cert", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	certPEM, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read cert response: %w", err)
	}

	if *outputPath != "" {
		if err := os.WriteFile(*outputPath, certPEM, 0644); err != nil {
			return fmt.Errorf("write cert to %s: %w", *outputPath, err)
		}
		if cfg.isJSON(false) {
			fmt.Fprintf(cmdStdout(), "{\"output\":%q}\n", *outputPath)
		} else {
			fmt.Fprintf(cmdStdout(), "Root CA certificate saved to %s\n", *outputPath)
		}
	} else {
		cmdStdout().Write(certPEM)
	}
	return nil
}

func cmdMITMAllowDeny(cfg *clientConfig, listType string, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro mitm %s <command> [options]\n\nCommands: list, add <pattern>, remove <pattern>", listType)
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "list":
		if err := parseNoArgs("mitm "+listType+" list", "crabbro mitm "+listType+" list", subArgs); err != nil {
			return err
		}
		return cmdMITMList(cfg, listType)
	case "add":
		pattern, err := parseMITMPatternArg(listType, "add", subArgs)
		if err != nil {
			return err
		}
		return cmdMITMAdd(cfg, listType, pattern)
	case "remove":
		pattern, err := parseMITMPatternArg(listType, "remove", subArgs)
		if err != nil {
			return err
		}
		return cmdMITMRemove(cfg, listType, pattern)
	default:
		return unknownCommandError(listType, sub, []string{"list", "add", "remove"})
	}
}

// parseMITMPatternArg validates the single pattern operand for allow/deny
// add/remove, rejecting leading unknown flags unless preceded by "--".
func parseMITMPatternArg(listType, action string, subArgs []string) (string, error) {
	usage := fmt.Sprintf("usage: crabbro mitm %s %s <pattern>", listType, action)
	if len(subArgs) == 0 {
		return "", usageErrorf("usage.missing_argument", "%s", usage)
	}
	if subArgs[0] == "--" {
		if len(subArgs) < 2 || strings.TrimSpace(subArgs[1]) == "" {
			return "", usageErrorf("usage.missing_argument", "%s", usage)
		}
		if len(subArgs) > 2 {
			return "", usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(subArgs[2:], " "))
		}
		return subArgs[1], nil
	}
	if strings.HasPrefix(subArgs[0], "-") {
		return "", flagUsageError(fmt.Errorf("flag provided but not defined: %s", subArgs[0]))
	}
	if strings.TrimSpace(subArgs[0]) == "" {
		return "", usageErrorf("usage.missing_argument", "%s", usage)
	}
	if err := parseNoArgs("mitm "+listType+" "+action, usage, subArgs[1:]); err != nil {
		return "", err
	}
	return subArgs[0], nil
}

func cmdMITMList(cfg *clientConfig, listType string) error {
	resp, err := doRequest(cfg, http.MethodGet, "/v1/mitm/"+listType, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	var result map[string][]string
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}

	patterns := result["patterns"]
	if cfg.isJSON(false) {
		if patterns == nil {
			patterns = []string{}
		}
		return json.NewEncoder(cmdStdout()).Encode(map[string]any{"list": listType, "patterns": patterns})
	}
	if len(patterns) == 0 {
		fmt.Fprintf(cmdStdout(), "No %s patterns configured.\n", listType)
		return nil
	}
	fmt.Fprintf(cmdStdout(), "%s patterns:\n", listType)
	for _, p := range patterns {
		fmt.Fprintf(cmdStdout(), "  - %s\n", p)
	}
	return nil
}

func cmdMITMAdd(cfg *clientConfig, listType string, pattern string) error {
	body := shared.MITMDomainRequest{Pattern: pattern}
	jsonBody, _ := json.Marshal(body)

	resp, err := doRequest(cfg, http.MethodPost, "/v1/mitm/"+listType, strings.NewReader(string(jsonBody)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}
	if cfg.isJSON(false) {
		return json.NewEncoder(cmdStdout()).Encode(map[string]any{"list": listType, "pattern": pattern, "added": true})
	}
	fmt.Fprintf(cmdStdout(), "Pattern %q added to %s list\n", pattern, listType)
	return nil
}

func cmdMITMRemove(cfg *clientConfig, listType, pattern string) error {
	path := fmt.Sprintf("/v1/mitm/%s?pattern=%s", listType, pattern)
	resp, err := doRequest(cfg, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}
	if cfg.isJSON(false) {
		return json.NewEncoder(cmdStdout()).Encode(map[string]any{"list": listType, "pattern": pattern, "removed": true})
	}
	fmt.Fprintf(cmdStdout(), "Pattern %q removed from %s list\n", pattern, listType)
	return nil
}

func formatPatterns(patterns []string) string {
	if len(patterns) == 0 {
		return "(none)"
	}
	return strings.Join(patterns, ", ")
}
