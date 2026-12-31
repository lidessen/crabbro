package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

func cmdSecrets(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro secrets <list|set|delete>")
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("secrets list", flag.ContinueOnError)
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro secrets list [--pretty]")
		}
		usePretty := cfg.isPretty(*pretty)
		resp, err := doRequest(cfg, http.MethodGet, "/v1/secrets", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
		}
		if !usePretty {
			fmt.Fprintln(cmdStdout(), string(raw))
			return nil
		}
		var out shared.SecretListResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			fmt.Fprintln(cmdStdout(), string(raw))
			return nil
		}
		if len(out.Secrets) == 0 {
			fmt.Fprintln(cmdStdout(), "no secrets stored")
			return nil
		}
		rows := make([][]string, 0, len(out.Secrets))
		for _, s := range out.Secrets {
			rows = append(rows, []string{
				s.Name,
				fmt.Sprintf("%dB", s.SizeBytes),
				s.UpdatedAt.Local().Format("2006-01-02 15:04:05"),
			})
		}
		return writeHumanTable(cmdStdout(), []string{"NAME", "SIZE", "UPDATED"}, rows)
	case "set":
		fs := flag.NewFlagSet("secrets set", flag.ContinueOnError)
		fromEnv := fs.String("from-env", "", "Read secret value from environment variable")
		setArgs := args[1:]
		name := ""
		nameFirst := false
		if len(setArgs) > 0 && !strings.HasPrefix(setArgs[0], "-") {
			name, setArgs = setArgs[0], setArgs[1:]
			nameFirst = true
		}
		if err := parseFlags(fs, setArgs); err != nil {
			return err
		}
		if !nameFirst && fs.NArg() == 1 {
			name = fs.Arg(0)
		} else if !nameFirst || fs.NArg() != 0 {
			return usageErrorf("usage.missing_argument", "usage: crabbro secrets set <name> [--from-env VAR]")
		}
		if name == "" {
			return usageErrorf("usage.missing_argument", "usage: crabbro secrets set <name> [--from-env VAR]")
		}
		var val string
		if *fromEnv != "" {
			val = os.Getenv(*fromEnv)
		} else {
			var prompt *tuiPrompt
			if nonInteractiveReason(true) == "" {
				prompt = tuiPromptFactory(commandContext(), cmdStdin(), cmdStderr())
			}
			if prompt == nil && tuiIsTerminal(cmdStdin()) {
				return &cliError{
					Code:     "usage.missing_input",
					Message:  "secret value requires an interactive terminal or a non-interactive input source",
					Hint:     "Pipe the secret via stdin or pass --from-env VAR (for example: printf '%s' \"$SECRET\" | crabbro secrets set <name>).",
					ExitCode: exitUsage,
				}
			}
			var err error
			val, err = readSecretValue(cmdStdin(), prompt)
			if errors.Is(err, errTUICanceled) {
				return canceledError("secret entry")
			}
			if err != nil {
				return err
			}
		}
		val = strings.TrimSpace(val)
		if val == "" {
			return fmt.Errorf("secret value is empty (pipe value via stdin or pass --from-env VAR)")
		}
		body, _ := json.Marshal(map[string]string{"name": name, "value": val})
		return printAPI(cfg, http.MethodPost, "/v1/secrets", bytes.NewReader(body))
	case "delete":
		return cmdSecretsDeleteTo(cfg, args[1:], cmdStdout())
	default:
		return unknownCommandError("secrets", args[0], []string{"list", "set", "delete"})
	}
}

func cmdSecretsDeleteTo(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("secrets delete", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro secrets delete <name> [--yes|-y] [--dry-run|-n]")
	}
	name := fs.Arg(0)
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if err := validateSecretTarget(rootCtx, cfg, name); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "delete_secret", name, fmt.Sprintf("delete secret %q", name))
	}
	if err := opts.requireConfirmation(fmt.Sprintf("delete secret %q", name)); err != nil {
		return err
	}
	if err := validateSecretTarget(rootCtx, cfg, name); err != nil {
		return err
	}
	resp, err := doRequestContext(rootCtx, cfg, http.MethodDelete, "/v1/secrets/"+name, nil)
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
		return writeSuccessJSON(out, "delete_secret", name, httpJSONAny(raw))
	}
	_, err = fmt.Fprintln(out, humanText(strings.TrimSpace(string(raw))))
	return err
}

func readSecretValue(input io.Reader, prompt *tuiPrompt) (string, error) {
	if prompt == nil {
		data, err := io.ReadAll(io.LimitReader(input, 64*1024))
		return string(data), err
	}
	rail := &tuiRailWriter{out: prompt.out, sym: prompt.symbols()}
	if err := rail.header("Crabbro Secrets"); err != nil {
		return "", err
	}
	value, err := prompt.passwordWithLabel("Enter secret value", "Secret value")
	switch {
	case errors.Is(err, errTUICanceled), errors.Is(err, errTUIInterrupted):
		if writeErr := rail.footer(tuiStatusCanceled, "Secret entry canceled."); writeErr != nil && err == nil {
			return "", writeErr
		}
	case err != nil:
		_ = rail.footer(tuiStatusFailed, "Secret entry failed.")
	default:
		if writeErr := rail.footer(tuiStatusSuccess, "Secret value entered."); writeErr != nil {
			return "", writeErr
		}
	}
	return value, err
}
