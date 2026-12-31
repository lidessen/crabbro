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
		for _, s := range out.Secrets {
			fmt.Fprintf(cmdStdout(), "%-28s %6dB  updated=%s\n", s.Name, s.SizeBytes, s.UpdatedAt.Local().Format("2006-01-02 15:04:05"))
		}
		return nil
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
			prompt := newTUIPrompt(context.Background(), cmdStdin(), cmdStdout())
			var err error
			val, err = readSecretValue(cmdStdin(), prompt)
			if errors.Is(err, errTUICanceled) {
				return &cliError{Code: "operation_canceled", Message: "secret entry canceled", Hint: "Pipe the value on stdin or pass --from-env VAR.", ExitCode: exitRuntime}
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
		pos, err := parsePositionals("secrets delete", "crabbro secrets delete <name>", args[1:], 1)
		if err != nil {
			return err
		}
		return printAPI(cfg, http.MethodDelete, "/v1/secrets/"+pos[0], nil)
	default:
		return unknownCommandError("secrets", args[0], []string{"list", "set", "delete"})
	}
}

func readSecretValue(input io.Reader, prompt *tuiPrompt) (string, error) {
	if prompt == nil {
		data, err := io.ReadAll(io.LimitReader(input, 64*1024))
		return string(data), err
	}
	if _, err := fmt.Fprintln(prompt.out, "┌  Crabbro Secrets"); err != nil {
		return "", err
	}
	value, err := prompt.passwordWithLabel("Enter secret value", "Secret value")
	switch {
	case errors.Is(err, errTUICanceled):
		_, writeErr := fmt.Fprintln(prompt.out, "└  Secret entry canceled.")
		if writeErr != nil {
			return "", writeErr
		}
	case err != nil:
		fmt.Fprintln(prompt.out, "└  ✗ Secret entry failed.")
	default:
		_, err = fmt.Fprintln(prompt.out, "└  ✓ Secret value entered.")
	}
	return value, err
}
