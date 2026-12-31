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

// osInstallCertCommand returns the OS-specific command to install a root CA.
func osInstallCertCommand(certPath string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		return "security", []string{"add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", certPath}
	case "linux":
		return "sudo", []string{"sh", "-c",
			fmt.Sprintf("cp %s /usr/local/share/ca-certificates/crabbro-root.crt && update-ca-certificates", certPath)}
	default:
		return "", nil
	}
}

// osUninstallCertCommand returns the OS-specific command to remove a root CA.
func osUninstallCertCommand(certPath string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		return "security", []string{"remove-trusted-cert", "-d", certPath}
	case "linux":
		return "sudo", []string{"sh", "-c",
			fmt.Sprintf("rm -f %s && update-ca-certificates", certPath)}
	default:
		return "", nil
	}
}

// cmdMITMInstallCA installs the root CA into the system trust store.
func cmdMITMInstallCA(cfg *clientConfig, args []string) error {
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
	if cmdName == "" {
		return fmt.Errorf("unsupported platform: %s\n\nInstall the certificate manually:\n  %s", runtime.GOOS, certPath)
	}
	action := "install the root CA certificate into the system trust store"
	if opts.DryRun {
		certPresent := true
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			certPresent = false
		}
		if opts.JSON {
			return json.NewEncoder(cmdStdout()).Encode(map[string]any{
				"ok": true, "dryRun": true, "action": "install_ca", "target": certPath,
				"certPresent": certPresent, "command": append([]string{cmdName}, cmdArgs...),
			})
		}
		if !certPresent {
			fmt.Fprintf(cmdStdout(), "dry-run: would download the root CA certificate to %s\n", certPath)
		}
		fmt.Fprintf(cmdStdout(), "dry-run: would %s (%s)\n", action, certPath)
		fmt.Fprintf(cmdStdout(), "dry-run: would run: %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return nil
	}
	if err := opts.requireConfirmation(action); err != nil {
		return err
	}
	manualHint := fmt.Sprintf("Install manually: %s %s", cmdName, strings.Join(cmdArgs, " "))

	// Check if the cert file exists locally. If not, try to download from daemon.
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		fmt.Fprintf(cmdStderr(), "CA certificate not found at %s\n", certPath)
		fmt.Fprintln(cmdStderr(), "Attempting to download from daemon...")

		// Ensure cert directory exists.
		if err := os.MkdirAll(caCertDir(), 0755); err != nil {
			return fmt.Errorf("creating cert directory: %w", err)
		}

		// Download cert from daemon.
		resp, err := doRequest(cfg, http.MethodGet, "/v1/mitm/cert", nil)
		if err != nil {
			return fmt.Errorf("cannot reach daemon to download certificate: %w\n\nStart the daemon with --mitm first, or place the certificate at %s", err, certPath)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("daemon returned %d: cannot download certificate\n\nStart the daemon with --mitm first, or place the certificate at %s", resp.StatusCode, certPath)
		}

		certPEM, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("reading certificate: %w", err)
		}
		if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
			return fmt.Errorf("writing certificate to %s: %w", certPath, err)
		}
		fmt.Fprintf(cmdStderr(), "Certificate saved to %s\n", certPath)
	} else if err != nil {
		return fmt.Errorf("checking certificate at %s: %w", certPath, err)
	} else {
		fmt.Fprintf(cmdStderr(), "Certificate found at %s\n", certPath)
	}

	fmt.Fprintln(cmdStderr())
	fmt.Fprintln(cmdStderr(), "The following command will modify your system trust store:")
	fmt.Fprintf(cmdStderr(), "  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
	fmt.Fprintln(cmdStderr())
	fmt.Fprintln(cmdStderr(), "WARNING: Installing a custom root CA authorizes the crabbro proxy to")
	fmt.Fprintln(cmdStderr(), "decrypt HTTPS traffic. Only proceed if you understand the security")
	fmt.Fprintln(cmdStderr(), "implications.")

	cmd := exec.Command(cmdName, cmdArgs...)
	if cfg.machineOutput() {
		cmd.Stdout = cmdStderr()
	} else {
		cmd.Stdout = cmdStdout()
	}
	cmd.Stderr = cmdStderr()
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(cmdStderr(), "Installation command failed: %v\n", err)
		fmt.Fprintf(cmdStderr(), "\nTo install manually, run:\n  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return &cliError{Code: "mitm.install_failed", Message: fmt.Sprintf("root CA installation failed: %v", err), Hint: manualHint, ExitCode: exitRuntime, Err: err}
	}

	if cfg.isJSON(false) {
		fmt.Fprintf(cmdStdout(), "{\"installed\":true,\"certPath\":%q}\n", certPath)
	} else {
		fmt.Fprintln(cmdStdout(), "Root CA certificate installed successfully.")
	}

	// Notify daemon best-effort.
	resp, err := doRequest(cfg, http.MethodPost, "/v1/mitm/cert-installed", strings.NewReader(`{"installed":true}`))
	if err != nil {
		fmt.Fprintf(cmdStderr(), "Warning: could not notify daemon: %v\n", err)
		return nil
	}
	resp.Body.Close()

	return nil
}

// cmdMITMUninstallCA removes the root CA from the system trust store.
func cmdMITMUninstallCA(cfg *clientConfig, args []string) error {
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
	if cmdName == "" {
		return fmt.Errorf("unsupported platform: %s\n\nRemove the certificate manually:\n  %s", runtime.GOOS, certPath)
	}
	action := "remove the root CA certificate from the system trust store"
	if opts.DryRun {
		certPresent := true
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			certPresent = false
		}
		if opts.JSON {
			return json.NewEncoder(cmdStdout()).Encode(map[string]any{
				"ok": true, "dryRun": true, "action": "uninstall_ca", "target": certPath,
				"certPresent": certPresent, "command": append([]string{cmdName}, cmdArgs...),
			})
		}
		if !certPresent {
			fmt.Fprintf(cmdStdout(), "dry-run: note: CA certificate is not present at %s\n", certPath)
		}
		fmt.Fprintf(cmdStdout(), "dry-run: would %s (%s)\n", action, certPath)
		fmt.Fprintf(cmdStdout(), "dry-run: would run: %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return nil
	}
	manualHint := fmt.Sprintf("Uninstall manually: %s %s", cmdName, strings.Join(cmdArgs, " "))

	// Check if the cert file exists.
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		fmt.Fprintf(cmdStderr(), "CA certificate not found at %s. Attempting uninstall anyway.\n", certPath)
	}

	fmt.Fprintln(cmdStderr())
	fmt.Fprintln(cmdStderr(), "The following command will modify your system trust store:")
	fmt.Fprintf(cmdStderr(), "  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
	fmt.Fprintln(cmdStderr())
	fmt.Fprintln(cmdStderr(), "WARNING: The crabbro proxy will no longer be able to decrypt HTTPS")
	fmt.Fprintln(cmdStderr(), "traffic without browser certificate warnings.")

	if err := opts.requireConfirmation(action); err != nil {
		return err
	}

	cmd := exec.Command(cmdName, cmdArgs...)
	if cfg.machineOutput() {
		cmd.Stdout = cmdStderr()
	} else {
		cmd.Stdout = cmdStdout()
	}
	cmd.Stderr = cmdStderr()
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(cmdStderr(), "Uninstall command failed: %v\n", err)
		fmt.Fprintf(cmdStderr(), "\nTo uninstall manually, run:\n  %s %s\n", cmdName, strings.Join(cmdArgs, " "))
		return &cliError{Code: "mitm.uninstall_failed", Message: fmt.Sprintf("root CA uninstallation failed: %v", err), Hint: manualHint, ExitCode: exitRuntime, Err: err}
	}

	if cfg.isJSON(false) {
		fmt.Fprintf(cmdStdout(), "{\"installed\":false,\"certPath\":%q}\n", certPath)
	} else {
		fmt.Fprintln(cmdStdout(), "Root CA certificate uninstalled successfully.")
	}

	// Notify daemon best-effort.
	resp, err := doRequest(cfg, http.MethodPost, "/v1/mitm/cert-installed", strings.NewReader(`{"installed":false}`))
	if err != nil {
		fmt.Fprintf(cmdStderr(), "Warning: could not notify daemon: %v\n", err)
		return nil
	}
	resp.Body.Close()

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
