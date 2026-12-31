package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
)

// ---------------------------------------------------------------------------
// Rules commands
// ---------------------------------------------------------------------------

func cmdRules(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules <command> [options]\n\nCommands: list, diagnose, create, get, enable, disable, delete, test, fixture")
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "list":
		return cmdRulesList(cfg, subArgs)
	case "diagnose":
		return cmdRulesDiagnose(cfg, subArgs)
	case "create":
		return cmdRulesCreate(cfg, subArgs)
	case "get":
		return cmdRulesGet(cfg, subArgs)
	case "enable":
		return cmdRulesEnable(cfg, subArgs)
	case "disable":
		return cmdRulesDisable(cfg, subArgs)
	case "delete":
		return cmdRulesDelete(cfg, subArgs)
	case "test":
		return cmdRulesTest(cfg, subArgs)
	case "fixture":
		return cmdRulesFixture(cfg, subArgs)
	case "from":
		return cmdRulesFrom(cfg, subArgs)
	case "draft":
		ctx := commandContext()
		if currentRun() == nil {
			var stop func()
			ctx, stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
		}
		return cmdRulesDraft(ctx, cfg, subArgs)
	case "validate":
		return cmdRulesValidate(subArgs)
	case "migrate":
		return cmdRulesMigrate(subArgs)
	case "preview":
		return cmdRulesPreview(cfg, subArgs)
	default:
		return unknownCommandError("rules", sub, []string{"list", "diagnose", "create", "get", "enable", "disable", "delete", "test", "fixture", "from", "draft", "validate", "migrate", "preview"})
	}
}

func cmdRulesDiagnose(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules diagnose", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", false, "JSON output")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules diagnose [--json] [--pretty]")
	}
	emitJSON := cfg.isJSON(*jsonOutput) && !cfg.isPretty(*pretty)
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/rules/diagnose", nil)
	if err != nil {
		return err
	}
	if emitJSON {
		fmt.Fprintln(cmdStdout(), string(raw))
		return nil
	}
	var result rulesDiagnoseResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	printRulesDiagnose(cmdStdout(), result)
	return nil
}

type rulesDiagnoseResponse struct {
	Complete bool              `json:"complete"`
	Files    []rule.FileStatus `json:"files"`
}

func printRulesDiagnose(w io.Writer, result rulesDiagnoseResponse) {
	fmt.Fprintf(w, "complete=%t files=%d\n", result.Complete, len(result.Files))
	const limit = 20
	for i, f := range result.Files {
		if i == limit {
			fmt.Fprintf(w, "  ... %d more files (use --json)\n", len(result.Files)-limit)
			break
		}
		fmt.Fprintf(w, "  %s live=%t draft=%t enabled=%t diagnostics=%d\n", boundedText(f.ID), f.Live, f.Draft, f.Enabled, len(f.Diagnostics))
		for j, d := range f.Diagnostics {
			if j == limit {
				fmt.Fprintf(w, "    ... %d more diagnostics (use --json)\n", len(f.Diagnostics)-limit)
				break
			}
			fmt.Fprintf(w, "    %s: %s\n", boundedText(d.Path), boundedText(d.Message))
		}
	}
}

// boundedText keeps diagnostic fields short and on one line.
func boundedText(s string) string {
	r := []rune(strings.Map(func(c rune) rune {
		if c < ' ' || c == 127 {
			return ' '
		}
		return c
	}, s))
	if len(r) > 200 {
		return string(r[:200]) + "..."
	}
	return string(r)
}

// cmdRulesList handles `crabbro rules list [--json|--pretty]`
func cmdRulesList(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules list", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules list [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)

	resp, err := doRequest(cfg, http.MethodGet, "/v1/rules", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if usePretty {
		var data shared.ListRulesResponse
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		printPrettyRules(data.Rules)
	} else {
		io.Copy(cmdStdout(), resp.Body)
		fmt.Fprintln(cmdStdout())
	}
	return nil
}

func printPrettyRules(rules []*shared.Rule) {
	if len(rules) == 0 {
		fmt.Fprintln(cmdStdout(), "No rules configured.")
		return
	}
	rows := make([][]string, 0, len(rules))
	for _, r := range rules {
		enabled := "yes"
		if !r.Enabled {
			enabled = "no"
		}
		name := r.Name
		if name == "" {
			name = "-"
		}
		rows = append(rows, []string{string(r.ID), name, fmt.Sprintf("%d", r.Priority), enabled, r.UpdatedAt.Format("2006-01-02 15:04:05")})
	}
	_ = writeHumanTable(cmdStdout(), []string{"ID", "NAME", "PRIORITY", "ENABLED", "UPDATED"}, rows)
}

// cmdRulesCreate handles `crabbro rules create <file> [--name <name>] [--priority <n>]`
func cmdRulesCreate(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules create", flag.ContinueOnError)
	name := fs.String("name", "", "Rule name")
	priority := fs.Int("priority", 0, "Rule priority")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules create <script-file> [--name <name>] [--priority <n>]")
	}

	filePath := fs.Arg(0)
	script, err := readRuleFile(filePath)
	if err != nil {
		return err
	}

	body := shared.CreateRuleRequest{
		Name:     *name,
		Priority: *priority,
		Script:   string(script),
	}

	jsonBody, _ := json.Marshal(body)
	resp, err := doRequest(cfg, http.MethodPost, "/v1/rules", bytes.NewReader(jsonBody))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	io.Copy(cmdStdout(), resp.Body)
	fmt.Fprintln(cmdStdout())
	return nil
}

// cmdRulesGet handles `crabbro rules get <id> [--json|--pretty]`
func cmdRulesGet(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules get", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules get <id> [--pretty]")
	}
	id := fs.Arg(0)
	usePretty := cfg.isPretty(*pretty)

	resp, err := doRequest(cfg, http.MethodGet, "/v1/rules/"+id, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if usePretty {
		var data shared.GetRuleResponse
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		printPrettyRule(&data.Rule)
	} else {
		io.Copy(cmdStdout(), resp.Body)
		fmt.Fprintln(cmdStdout())
	}
	return nil
}

func printPrettyRule(r *shared.Rule) {
	enabled := "yes"
	if !r.Enabled {
		enabled = "no"
	}
	fmt.Fprintf(cmdStdout(), "ID:        %s\n", string(r.ID))
	fmt.Fprintf(cmdStdout(), "Name:      %s\n", humanText(r.Name))
	fmt.Fprintf(cmdStdout(), "Priority:  %d\n", r.Priority)
	fmt.Fprintf(cmdStdout(), "Enabled:   %s\n", enabled)
	fmt.Fprintf(cmdStdout(), "Created:   %s\n", r.CreatedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(cmdStdout(), "Updated:   %s\n", r.UpdatedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(cmdStdout(), "Script:\n%s\n", humanBlock(r.Script))
}

// cmdRulesEnable handles `crabbro rules enable <id>`
func cmdRulesEnable(cfg *clientConfig, args []string) error {
	pos, err := parsePositionals("rules enable", "crabbro rules enable <id>", args, 1)
	if err != nil {
		return err
	}
	return toggleRule(cfg, pos[0], true)
}

// cmdRulesDisable handles `crabbro rules disable <id>`
func cmdRulesDisable(cfg *clientConfig, args []string) error {
	pos, err := parsePositionals("rules disable", "crabbro rules disable <id>", args, 1)
	if err != nil {
		return err
	}
	return toggleRule(cfg, pos[0], false)
}

func toggleRule(cfg *clientConfig, id string, enabled bool) error {
	body := shared.ToggleRuleRequest{Enabled: enabled}
	jsonBody, _ := json.Marshal(body)

	resp, err := doRequest(cfg, http.MethodPost, "/v1/rules/"+id+"/toggle", bytes.NewReader(jsonBody))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if cfg.isJSON(false) {
		return json.NewEncoder(cmdStdout()).Encode(map[string]any{"id": id, "enabled": enabled})
	}
	fmt.Fprintf(cmdStdout(), "Rule %s %s\n", id, map[bool]string{true: "enabled", false: "disabled"}[enabled])
	return nil
}

// cmdRulesDelete handles `crabbro rules delete <id> [--yes|-y] [--dry-run|-n]`
func cmdRulesDelete(cfg *clientConfig, args []string) error {
	return cmdRulesDeleteTo(cfg, args, cmdStdout())
}

func cmdRulesDeleteTo(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("rules delete", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules delete <id> [--yes|-y] [--dry-run|-n]")
	}
	id := fs.Arg(0)
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if err := validateRuleTarget(rootCtx, cfg, id); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "delete_rule", id, fmt.Sprintf("delete rule %q", id))
	}
	if err := opts.requireConfirmation(fmt.Sprintf("delete rule %q", id)); err != nil {
		return err
	}
	if err := validateRuleTarget(rootCtx, cfg, id); err != nil {
		return err
	}

	resp, err := doRequestContext(rootCtx, cfg, http.MethodDelete, "/v1/rules/"+id, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	if asJSON {
		return writeSuccessJSON(out, "delete_rule", id, map[string]any{"deleted": true, "id": id})
	}
	_, err = fmt.Fprintf(out, "Rule %s deleted\n", id)
	return err
}

// cmdRulesTest handles `crabbro rules test <rule-file> --fixture <name> [--json|--pretty]`
func cmdRulesTest(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules test", flag.ContinueOnError)
	fixture := fs.String("fixture", "", "Fixture name (required)")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules test <rule-file> --fixture <name> [--pretty]")
	}
	filePath := fs.Arg(0)
	usePretty := cfg.isPretty(*pretty)
	if *fixture == "" {
		return usageErrorf("usage.missing_argument", "--fixture <name> is required")
	}

	script, err := readRuleFile(filePath)
	if err != nil {
		return err
	}

	body := shared.TestRuleRequest{
		RuleScript: string(script),
		Fixture:    *fixture,
	}

	jsonBody, _ := json.Marshal(body)
	resp, err := doRequest(cfg, http.MethodPost, "/v1/rules/test", bytes.NewReader(jsonBody))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if usePretty {
		var data shared.TestRuleResponse
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		printPrettyTestResult(data)
	} else {
		io.Copy(cmdStdout(), resp.Body)
		fmt.Fprintln(cmdStdout())
	}
	return nil
}

func printPrettyTestResult(r shared.TestRuleResponse) {
	fmt.Fprintf(cmdStdout(), "Matched:    %t\n", r.Matched)
	fmt.Fprintf(cmdStdout(), "Duration:   %d ms\n", r.DurationMs)
	fmt.Fprintf(cmdStdout(), "Valid:      %t\n", r.SchemaValid)
	if len(r.SchemaErrs) > 0 {
		fmt.Fprintf(cmdStdout(), "Schema err: %s\n", humanText(strings.Join(r.SchemaErrs, "; ")))
	}
	if r.Error != "" {
		fmt.Fprintf(cmdStdout(), "Error:      %s\n", humanText(r.Error))
	}
	if len(r.Actions) > 0 {
		fmt.Fprintln(cmdStdout(), "Actions:")
		for _, a := range r.Actions {
			paramsJSON, _ := json.Marshal(a.Params)
			fmt.Fprintf(cmdStdout(), "  - %s %s\n", humanText(string(a.Type)), humanText(string(paramsJSON)))
		}
	}
}

// ---------------------------------------------------------------------------
// Fixture commands (under `crabbro rules fixture`)
// ---------------------------------------------------------------------------

func cmdRulesFixture(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules fixture <command> [options]\n\nCommands: save, list, delete")
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "save":
		return cmdFixtureSave(cfg, subArgs)
	case "list":
		return cmdFixtureList(cfg, subArgs)
	case "delete":
		return cmdFixtureDelete(cfg, subArgs)
	default:
		return unknownCommandError("fixture", sub, []string{"save", "list", "delete"})
	}
}

// cmdFixtureSave handles `crabbro rules fixture save <request-id> <name>`
func cmdFixtureSave(cfg *clientConfig, args []string) error {
	pos, err := parsePositionals("rules fixture save", "crabbro rules fixture save <request-id> <name>", args, 2)
	if err != nil {
		return err
	}

	body := map[string]string{
		"requestId": pos[0],
		"name":      pos[1],
	}
	jsonBody, _ := json.Marshal(body)

	resp, err := doRequest(cfg, http.MethodPost, "/v1/fixtures", bytes.NewReader(jsonBody))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if cfg.isJSON(false) {
		return json.NewEncoder(cmdStdout()).Encode(map[string]any{"name": pos[1], "saved": true})
	}
	fmt.Fprintf(cmdStdout(), "Fixture %q saved\n", humanText(pos[1]))
	return nil
}

// cmdFixtureList handles `crabbro rules fixture list [--json|--pretty]`
func cmdFixtureList(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules fixture list", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules fixture list [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)

	resp, err := doRequest(cfg, http.MethodGet, "/v1/fixtures", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}

	if usePretty {
		var fixtures []shared.FixtureSummary
		if err := json.NewDecoder(resp.Body).Decode(&fixtures); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if len(fixtures) == 0 {
			fmt.Fprintln(cmdStdout(), "No fixtures saved.")
			return nil
		}
		rows := make([][]string, 0, len(fixtures))
		for _, f := range fixtures {
			rows = append(rows, []string{f.Name, f.Method, f.Host, f.Path})
		}
		_ = writeHumanTable(cmdStdout(), []string{"NAME", "METHOD", "HOST", "PATH"}, rows)
	} else {
		io.Copy(cmdStdout(), resp.Body)
		fmt.Fprintln(cmdStdout())
	}
	return nil
}

// cmdFixtureDelete handles `crabbro rules fixture delete <name> [--yes|-y] [--dry-run|-n]`
func cmdFixtureDelete(cfg *clientConfig, args []string) error {
	return cmdFixtureDeleteTo(cfg, args, cmdStdout())
}

func cmdFixtureDeleteTo(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("rules fixture delete", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules fixture delete <name> [--yes|-y] [--dry-run|-n]")
	}
	name := fs.Arg(0)
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if err := validateFixtureTarget(rootCtx, cfg, name); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "delete_fixture", name, fmt.Sprintf("delete fixture %q", name))
	}
	if err := opts.requireConfirmation(fmt.Sprintf("delete fixture %q", name)); err != nil {
		return err
	}
	if err := validateFixtureTarget(rootCtx, cfg, name); err != nil {
		return err
	}
	resp, err := doRequestContext(rootCtx, cfg, http.MethodDelete, "/v1/fixtures/"+name, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	if asJSON {
		return writeSuccessJSON(out, "delete_fixture", name, map[string]any{"deleted": true, "name": name})
	}
	_, err = fmt.Fprintf(out, "Fixture %q deleted\n", humanText(name))
	return err
}

func cmdRulesFrom(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules from", flag.ContinueOnError)
	action := fs.String("action", "mock", "mock, block, header, rewrite, or tag")
	name := fs.String("name", "", "Rule name")
	apply := fs.Bool("apply", true, "Create the rule on the daemon")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules from <request-id> [--action mock] [--name n] [--apply=false]")
	}
	id := fs.Arg(0)
	resp, err := doRequest(cfg, http.MethodGet, "/v1/requests/"+id+"?include=body", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", readBody(resp.Body))
	}
	var detail shared.RequestDetailResponse
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		return err
	}
	body := ""
	if detail.ResponseBody != nil {
		body = *detail.ResponseBody
	}
	ctype := ""
	if detail.Request.ResponseHeaders != nil {
		ctype = detail.Request.ResponseHeaders["Content-Type"]
	}
	script := rule.Scaffold(&detail.Request, *action, body, ctype)
	ruleName := *name
	if ruleName == "" {
		ruleName = "from-" + string(detail.Request.ID)
	}
	if !*apply {
		fmt.Fprint(cmdStdout(), script)
		return nil
	}
	payload, _ := json.Marshal(shared.CreateRuleRequest{Name: ruleName, Script: script})
	return printAPI(cfg, http.MethodPost, "/v1/rules", bytes.NewReader(payload))
}

func cmdRulesDraft(ctx context.Context, cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules draft", flag.ContinueOnError)
	from := fs.String("from", "", "Captured request id to use as context")
	apply := fs.Bool("apply", false, "Create the drafted rule")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	desc := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if desc == "" {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules draft \"<description>\" [--from <id>] [--apply]")
	}
	payload, _ := json.Marshal(map[string]any{
		"description": desc,
		"requestId":   *from,
		"apply":       *apply,
	})
	status, raw, err := modelResponse(ctx, cfg, "/v1/rules/draft", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	fmt.Fprintln(cmdStdout(), strings.TrimSpace(string(raw)))
	return nil
}

func cmdRulesValidate(args []string) error {
	pos, err := parsePositionals("rules validate", "crabbro rules validate <file>", args, 1)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(pos[0])
	if err != nil {
		return err
	}
	diags := rule.Validate(string(b), true, nil)
	enc := json.NewEncoder(cmdStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"ok": len(diags) == 0, "diagnostics": diags})
}

func cmdRulesMigrate(args []string) error {
	fs := flag.NewFlagSet("rules migrate", flag.ContinueOnError)
	id := fs.String("id", "migrated", "Rule id for the wrapper")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro rules migrate <file.js> [--id name]")
	}
	b, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	out, err := rule.Migrate(*id, string(b))
	if err != nil {
		return err
	}
	fmt.Fprint(cmdStdout(), out)
	return nil
}

func cmdRulesPreview(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("rules preview", flag.ContinueOnError)
	method := fs.String("method", "GET", "Request method")
	host := fs.String("host", "", "Host")
	path := fs.String("path", "/", "Path")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro rules preview [--method GET] [--host H] [--path /]")
	}
	payload, _ := json.Marshal(map[string]any{"method": *method, "host": *host, "path": *path})
	return printAPI(cfg, http.MethodPost, "/v1/rules/preview", bytes.NewReader(payload))
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// readBody reads the full response body into a string.
func readBody(r io.Reader) string {
	data, _ := io.ReadAll(r)
	return strings.TrimSpace(string(data))
}

// readRuleFile reads a rule script file. Rules are YAML rule v1 documents;
// a .js file is legacy JavaScript, which no rule path accepts anymore —
// say so and point at the converter.
func readRuleFile(path string) (string, error) {
	if strings.HasSuffix(strings.ToLower(path), ".js") {
		return "", fmt.Errorf("%s is legacy JavaScript; rules are YAML — convert it first: crabbro rules migrate %s", path, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading rule file: %w", err)
	}
	return string(b), nil
}
