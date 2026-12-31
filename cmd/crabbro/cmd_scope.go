package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func cmdSources(cfg *clientConfig, args []string) error {
	if len(args) == 0 {
		return printAPI(cfg, http.MethodGet, "/v1/sources", nil)
	}
	if strings.HasPrefix(args[0], "-") {
		return flagUsageError(fmt.Errorf("flag provided but not defined: %s", args[0]))
	}
	switch args[0] {
	case "list":
		if err := parseNoArgs("sources list", "crabbro sources list", args[1:]); err != nil {
			return err
		}
		return printAPI(cfg, http.MethodGet, "/v1/sources", nil)
	case "get":
		pos, err := parsePositionals("sources get", "crabbro sources get <id>", args[1:], 1)
		if err != nil {
			return err
		}
		return printAPI(cfg, http.MethodGet, "/v1/sources/"+pos[0], nil)
	default:
		return unknownCommandError("sources", args[0], []string{"list", "get"})
	}
}

func cmdScope(cfg *clientConfig, args []string) error {
	if len(args) == 0 || args[0] == "status" {
		if len(args) > 0 {
			if err := parseNoArgs("scope status", "crabbro scope status", args[1:]); err != nil {
				return err
			}
		}
		return printAPI(cfg, http.MethodGet, "/v1/scope", nil)
	}
	op := args[0]
	if strings.HasPrefix(op, "-") {
		return flagUsageError(fmt.Errorf("flag provided but not defined: %s", op))
	}
	expr, err := parseScopeExpression(args[1:])
	if err != nil {
		return err
	}
	switch op {
	case "pick", "omit", "off", "on", "reset", "bypass":
	default:
		return unknownCommandError("scope", op, []string{"status", "pick", "omit", "off", "on", "reset", "bypass"})
	}
	body, _ := json.Marshal(map[string]any{"op": op, "expr": expr})
	return printAPI(cfg, http.MethodPost, "/v1/scope", bytes.NewReader(body))
}

// parseScopeExpression rejects unknown leading flags while preserving "--" as
// an end-of-options marker so expressions may begin with a dash.
func parseScopeExpression(args []string) ([]string, error) {
	expr := []string{}
	terminated := false
	for _, a := range args {
		if terminated {
			expr = append(expr, a)
			continue
		}
		if a == "--" {
			terminated = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			return nil, flagUsageError(fmt.Errorf("flag provided but not defined: %s", a))
		}
		expr = append(expr, a)
	}
	return expr, nil
}
