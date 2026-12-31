package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

func cmdRecord(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro record <start|stop|status>")
	}
	switch args[0] {
	case "start":
		name := ""
		fs := flag.NewFlagSet("record start", flag.ContinueOnError)
		fs.StringVar(&name, "name", "", "Session name")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro record start [--name name]")
		}
		body, _ := json.Marshal(map[string]string{"name": name})
		return printAPI(cfg, http.MethodPost, "/v1/sessions", bytes.NewReader(body))
	case "stop":
		if len(args) > 1 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro record stop")
		}
		cur, err := getJSON(cfg, "/v1/sessions/current")
		if err != nil {
			return err
		}
		sess, _ := cur["session"].(map[string]any)
		if sess == nil || sess["id"] == nil {
			return fmt.Errorf("no recording session is active")
		}
		id, _ := sess["id"].(string)
		return printAPI(cfg, http.MethodPost, "/v1/sessions/"+id+"/stop", nil)
	case "status":
		if len(args) > 1 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro record status")
		}
		return printAPI(cfg, http.MethodGet, "/v1/sessions/current", nil)
	default:
		return unknownCommandError("record", args[0], []string{"start", "stop", "status"})
	}
}

func cmdFind(ctx context.Context, cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	typ := fs.String("type", "", "Only flows of this resource type")
	initiator := fs.String("initiator", "", "Only flows with this initiator URL")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return usageErrorf("usage.missing_argument", "usage: crabbro find \"<what you are looking for>\"")
	}
	usePretty := cfg.isPretty(*pretty)
	body, _ := json.Marshal(map[string]any{"query": query, "type": *typ, "initiator": *initiator})
	status, raw, err := modelResponse(ctx, cfg, "/v1/find", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	if !usePretty {
		fmt.Fprintln(cmdStdout(), string(raw))
		return nil
	}
	var parsed sharedFind
	if err := json.Unmarshal(raw, &parsed); err != nil {
		fmt.Fprintln(cmdStdout(), string(raw))
		return nil
	}
	if len(parsed.Hits) == 0 {
		fmt.Fprintln(cmdStdout(), "no matching flows")
		return nil
	}
	for _, h := range parsed.Hits {
		fmt.Fprintf(cmdStdout(), "%s  score=%.2f  %s\n", h.RequestID, h.Score, h.Reason)
	}
	return nil
}

type sharedFind struct {
	Hits []struct {
		RequestID string  `json:"requestId"`
		Score     float64 `json:"score"`
		Reason    string  `json:"reason"`
	} `json:"hits"`
}

func cmdVerify(cfg *clientConfig, args []string) error {
	if len(args) < 1 || args[0] != "replay" {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro verify replay <request-id> [--expect-status N] [--expect-body-contains TEXT]")
	}
	fs := flag.NewFlagSet("verify replay", flag.ContinueOnError)
	status := fs.Int("expect-status", 0, "Expected HTTP status")
	contains := fs.String("expect-body-contains", "", "Substring expected in the response body")
	if err := parseFlags(fs, reorderFlags(fs, args[1:])); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "usage: crabbro verify replay <request-id>")
	}
	body, _ := json.Marshal(shared.VerifyRequest{
		RequestID:          fs.Arg(0),
		ExpectStatus:       *status,
		ExpectBodyContains: *contains,
	})
	return printAPI(cfg, http.MethodPost, "/v1/verify/replay", bytes.NewReader(body))
}

func cmdHistory(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro history <status|prune>")
	}
	switch args[0] {
	case "status":
		if len(args) > 1 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro history status")
		}
		return printAPI(cfg, http.MethodGet, "/v1/history", nil)
	case "prune":
		return cmdHistoryPrune(cfg, args[1:])
	default:
		return unknownCommandError("history", args[0], []string{"status", "prune"})
	}
}

func cmdHistoryPrune(cfg *clientConfig, args []string) error {
	return cmdHistoryPruneTo(cfg, args, cmdStdout())
}

func cmdHistoryPruneTo(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("history prune", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro history prune [--yes|-y] [--dry-run|-n]")
	}
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if err := validateHistoryTarget(rootCtx, cfg); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "prune_history", "", "prune expired exchanges from history")
	}
	if err := opts.requireConfirmation("prune expired exchanges from history"); err != nil {
		return err
	}
	if err := validateHistoryTarget(rootCtx, cfg); err != nil {
		return err
	}
	resp, err := doRequestContext(rootCtx, cfg, http.MethodPost, "/v1/history/prune", nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	if asJSON {
		return writeSuccessJSON(out, "prune_history", "", httpJSONAny(raw))
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func cmdDecision(cfg *clientConfig, args []string) error {
	if len(args) > 0 && args[0] != "status" {
		if strings.HasPrefix(args[0], "-") {
			return flagUsageError(fmt.Errorf("flag provided but not defined: %s", args[0]))
		}
		return usageErrorf("usage.invalid_arguments", "usage: crabbro decision status")
	}
	if len(args) > 1 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro decision status")
	}
	return printAPI(cfg, http.MethodGet, "/v1/decision", nil)
}

func printAPITo(ctx context.Context, cfg *clientConfig, method, path string, body io.Reader, out io.Writer) error {
	resp, err := doRequestContext(ctx, cfg, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func printAPI(cfg *clientConfig, method, path string, body io.Reader) error {
	return printAPITo(context.Background(), cfg, method, path, body, cmdStdout())
}

func getJSON(cfg *clientConfig, path string) (map[string]any, error) {
	resp, err := doRequest(cfg, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
