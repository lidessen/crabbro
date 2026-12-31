package main

import (
	"encoding/json"
	"flag"
	"fmt"

	"github.com/lidessen/crabbro/internal/shared"
)

// cmdStatus implements the "status" command, querying daemon health and
// configuration.
func cmdStatus(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro status [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)

	resp, err := doRequest(cfg, "GET", "/v1/status", nil)
	if err != nil {
		return fmt.Errorf("failed to connect to daemon: %w", err)
	}
	defer resp.Body.Close()

	var status shared.StatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if usePretty {
		fmt.Fprintf(cmdStdout(), "Version:       %s\n", humanText(status.Version))
		fmt.Fprintf(cmdStdout(), "PID:           %d\n", status.PID)
		fmt.Fprintf(cmdStdout(), "Executable:    %s\n", humanText(status.Executable))
		fmt.Fprintf(cmdStdout(), "Uptime:        %s\n", formatDuration(status.UptimeSeconds))
		fmt.Fprintf(cmdStdout(), "Proxy Addr:    %s\n", humanText(status.ProxyAddr))
		fmt.Fprintf(cmdStdout(), "Requests:      %d\n", status.RequestCount)
		fmt.Fprintf(cmdStdout(), "Rules:         %d\n", status.RuleCount)
	} else {
		enc := json.NewEncoder(cmdStdout())
		enc.SetIndent("", "  ")
		enc.Encode(status)
	}
	return nil
}
