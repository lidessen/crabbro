package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

// doctorResult holds all diagnostic information collected by the doctor.
type doctorResult struct {
	DaemonRunning     bool     `json:"daemonRunning"`
	ProxyListening    bool     `json:"proxyListening"`
	ProxyAddr         string   `json:"proxyAddr,omitempty"`
	MITMConfigured    bool     `json:"mitmConfigured"`
	MITMEnabled       bool     `json:"mitmEnabled"`
	MITMCertExists    bool     `json:"mitmCertExists"`
	MITMCertInstalled bool     `json:"mitmCertInstalled"`
	RulesCount        int      `json:"rulesCount,omitempty"`
	RequestsCaptured  int64    `json:"requestsCaptured,omitempty"`
	Issues            []string `json:"issues"`
}

// cmdDoctor implements the "doctor" command.
func cmdDoctor(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fix := fs.Bool("fix", false, "Attempt to fix detected issues")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro doctor [--fix] [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)

	result := doctorResult{
		Issues: []string{},
	}

	// Check daemon connectivity.
	status, err := fetchStatus(cfg)
	if err != nil {
		result.Issues = append(result.Issues, fmt.Sprintf(
			"Cannot reach daemon: %v. Start it with 'crabbrod' in another terminal.", err))
	} else {
		result.DaemonRunning = true
		result.ProxyAddr = status.ProxyAddr
		result.ProxyListening = status.UptimeSeconds > 0
		result.MITMEnabled = status.MITMEnabled
		result.RulesCount = status.RuleCount
		result.RequestsCaptured = status.RequestCount

		// MITM status from daemon status response includes configured and installed.
		// If MITMEnabled or MITMCertInstalled were reported, MITM is configured.
		if status.MITMEnabled || status.MITMCertInstalled {
			result.MITMConfigured = true
		}
	}

	// Check CA cert file existence.
	certPath := defaultCertPath()
	if _, err := os.Stat(certPath); err == nil {
		result.MITMCertExists = true
	}

	// Check if CA is installed in system trust store (when daemon unreachable).
	if !result.DaemonRunning {
		result.MITMCertInstalled = checkCertInstalledDirect()
	}

	// Detect issues.
	if !result.DaemonRunning {
		// Already added the connection issue above.
	} else {
		if status.MITMEnabled && !result.MITMCertInstalled {
			result.Issues = append(result.Issues,
				"MITM is enabled but the CA certificate is not installed in the system trust store. Run 'crabbro mitm install-ca' to install it.")
		}
		if !status.MITMEnabled && result.MITMCertInstalled {
			result.Issues = append(result.Issues,
				"CA certificate is installed but MITM is disabled. Run 'crabbro mitm enable' to enable interception.")
		}
	}

	if !result.MITMCertExists && result.MITMConfigured {
		result.Issues = append(result.Issues,
			"MITM CA certificate file not found. Start the daemon with --mitm to generate it, or run 'crabbro mitm cert --output "+certPath+"' to download it.")
	}

	if len(result.Issues) == 0 {
		if result.DaemonRunning {
			result.Issues = append(result.Issues, "All checks passed.")
		} else {
			result.Issues = append(result.Issues, "No issues detected locally. Start the daemon for a full check.")
		}
	}

	// Handle --fix before rendering the diagnostic result so a failed fix
	// returns a single error envelope instead of mixing result JSON with an
	// error document.
	if *fix && len(result.Issues) > 0 {
		if err := runDoctorFixes(cfg, result); err != nil {
			var ce *cliError
			if errors.As(err, &ce) && ce.Details == nil {
				ce.Details = map[string]any{"daemonRunning": result.DaemonRunning, "issues": result.Issues}
			}
			return err
		}
	}

	if usePretty {
		printDoctorPretty(result)
	} else {
		enc := json.NewEncoder(cmdStdout())
		enc.SetIndent("", "  ")
		enc.Encode(result)
	}

	return nil
}

// fetchStatus queries the daemon status endpoint.
func fetchStatus(cfg *clientConfig) (*shared.StatusResponse, error) {
	resp, err := doRequest(cfg, "GET", "/v1/status", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("daemon returned status %d", resp.StatusCode)
	}

	var status shared.StatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return nil, fmt.Errorf("decoding daemon response: %w", err)
	}
	return &status, nil
}

// checkCertInstalledDirect checks the system trust store directly for the crabbro root CA.
func checkCertInstalledDirect() bool {
	switch runtime.GOOS {
	case "darwin":
		cmd := exec.Command("security", "find-certificate", "-c", "crabbro root CA", "-p")
		output, err := cmd.Output()
		if err != nil {
			return false
		}
		return strings.Contains(string(output), "BEGIN CERTIFICATE")
	default:
		// Linux: check if the cert file exists in the system ca-certificates directory.
		if _, err := os.Stat("/usr/local/share/ca-certificates/crabbro-root.crt"); err == nil {
			return true
		}
		return false
	}
}

// printDoctorPretty prints the doctor results in human-readable format.
func printDoctorPretty(r doctorResult) {
	fmt.Fprintln(cmdStdout(), "=== crabbro Doctor ===")
	fmt.Fprintln(cmdStdout())
	fmt.Fprintf(cmdStdout(), "Daemon Running:   %t\n", r.DaemonRunning)
	fmt.Fprintf(cmdStdout(), "Proxy Listening:  %t\n", r.ProxyListening)
	if r.ProxyAddr != "" {
		fmt.Fprintf(cmdStdout(), "Proxy Address:    %s\n", humanText(r.ProxyAddr))
	}
	fmt.Fprintf(cmdStdout(), "MITM Configured:  %t\n", r.MITMConfigured)
	fmt.Fprintf(cmdStdout(), "MITM Enabled:     %t\n", r.MITMEnabled)
	fmt.Fprintf(cmdStdout(), "MITM Cert Exists: %t\n", r.MITMCertExists)
	fmt.Fprintf(cmdStdout(), "MITM Cert Installed: %t\n", r.MITMCertInstalled)
	if r.RulesCount > 0 {
		fmt.Fprintf(cmdStdout(), "Rules:            %d\n", r.RulesCount)
	}
	if r.RequestsCaptured > 0 {
		fmt.Fprintf(cmdStdout(), "Requests:         %d\n", r.RequestsCaptured)
	}
	fmt.Fprintln(cmdStdout())
	fmt.Fprintln(cmdStdout(), "Issues:")
	for _, issue := range r.Issues {
		fmt.Fprintf(cmdStdout(), "  - %s\n", humanText(issue))
	}
}

// runDoctorFixes attempts to fix detected issues automatically. Every failed
// or unavailable fix is returned to the caller so `doctor --fix` never exits 0
// with unresolved issues.
func runDoctorFixes(cfg *clientConfig, result doctorResult) error {
	var problems []string
	for _, issue := range result.Issues {
		if issue == "All checks passed." || issue == "No issues detected locally. Start the daemon for a full check." {
			continue
		}

		switch {
		case strings.Contains(issue, "CA certificate is installed but MITM is disabled"):
			confirmed, err := confirmInteractive(rootCtx, "MITM is disabled. Enable it?")
			if err != nil {
				return err
			}
			if !confirmed {
				problems = append(problems, "fix canceled: "+issue)
				continue
			}
			resp, err := doRequestContext(rootCtx, cfg, http.MethodPost, "/v1/mitm/enable", nil)
			if err != nil {
				fmt.Fprintf(cmdStderr(), "Failed to enable MITM: %v\n", err)
				problems = append(problems, "enable MITM: "+err.Error())
				continue
			}
			if resp.StatusCode >= http.StatusBadRequest {
				body := readBody(resp.Body)
				resp.Body.Close()
				fmt.Fprintf(cmdStderr(), "Failed to enable MITM: HTTP %d: %s\n", resp.StatusCode, humanText(string(body)))
				problems = append(problems, fmt.Sprintf("enable MITM: HTTP %d: %s", resp.StatusCode, body))
				continue
			}
			resp.Body.Close()
			fmt.Fprintln(cmdStderr(), "MITM enabled.")

		case strings.Contains(issue, "MITM is enabled but the CA certificate is not installed"):
			confirmed, err := confirmInteractive(rootCtx, "Install the root CA certificate into the system trust store?")
			if err != nil {
				return err
			}
			if !confirmed {
				problems = append(problems, "fix canceled: "+issue)
				continue
			}
			if err := cmdMITMInstallCA(cfg, []string{"--yes"}); err != nil {
				fmt.Fprintf(cmdStderr(), "Failed to install CA: %v\n", err)
				problems = append(problems, "install CA: "+err.Error())
			}

		case strings.Contains(issue, "MITM CA certificate file not found"):
			fmt.Fprintln(cmdStderr(), "Start the daemon with --mitm to generate the CA certificate.")
			confirmed, err := confirmInteractive(rootCtx, "Start daemon now?")
			if err != nil {
				return err
			}
			if !confirmed {
				problems = append(problems, "fix canceled: "+issue)
				continue
			}
			// Launch crabbrod in background with mitm enabled.
			cmd := exec.Command("crabbrod", "--mitm")
			if err := cmd.Start(); err != nil {
				fmt.Fprintf(cmdStderr(), "Failed to start daemon: %v\n", err)
				fmt.Fprintf(cmdStderr(), "Run manually: crabbrod --mitm\n")
				problems = append(problems, "start daemon: "+err.Error())
			} else {
				fmt.Fprintln(cmdStderr(), "Daemon started. Check status with 'crabbro doctor'.")
			}

		default:
			fmt.Fprintf(cmdStderr(), "No auto-fix available for: %s\n", humanText(issue))
			problems = append(problems, "no auto-fix available for: "+issue)
		}
	}
	if len(problems) > 0 {
		return &cliError{
			Code:     "doctor.fix_failed",
			Message:  strings.Join(problems, "; "),
			Hint:     "Resolve the reported issues manually and rerun 'crabbro doctor'.",
			ExitCode: exitRuntime,
		}
	}
	return nil
}
