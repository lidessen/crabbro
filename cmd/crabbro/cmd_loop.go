package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"

	"github.com/lidessen/crabbro/internal/shared"
	"io"
	"net/http"
	"strings"
)

func cmdRecord(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: crabbro record <start|stop|status>")
	}
	switch args[0] {
	case "start":
		name := ""
		fs := flag.NewFlagSet("record start", flag.ContinueOnError)
		fs.StringVar(&name, "name", "", "Session name")
		fs.Parse(args[1:])
		body, _ := json.Marshal(map[string]string{"name": name})
		return printAPI(cfg, http.MethodPost, "/v1/sessions", bytes.NewReader(body))
	case "stop":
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
		return printAPI(cfg, http.MethodGet, "/v1/sessions/current", nil)
	default:
		return fmt.Errorf("unknown record command: %s", args[0])
	}
}

func cmdFind(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	typ := fs.String("type", "", "Only flows of this resource type")
	initiator := fs.String("initiator", "", "Only flows with this initiator URL")
	fs.Parse(args)
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return fmt.Errorf("usage: crabbro find \"<what you are looking for>\"")
	}
	body, _ := json.Marshal(map[string]any{"query": query, "type": *typ, "initiator": *initiator})
	resp, err := doRequest(cfg, http.MethodPost, "/v1/find", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	if !*pretty {
		fmt.Println(string(raw))
		return nil
	}
	var parsed sharedFind
	if err := json.Unmarshal(raw, &parsed); err != nil {
		fmt.Println(string(raw))
		return nil
	}
	if len(parsed.Hits) == 0 {
		fmt.Println("no matching flows")
		return nil
	}
	for _, h := range parsed.Hits {
		fmt.Printf("%s  score=%.2f  %s\n", h.RequestID, h.Score, h.Reason)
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
		return fmt.Errorf("usage: crabbro verify replay <request-id> [--expect-status N] [--expect-body-contains TEXT]")
	}
	fs := flag.NewFlagSet("verify replay", flag.ContinueOnError)
	status := fs.Int("expect-status", 0, "Expected HTTP status")
	contains := fs.String("expect-body-contains", "", "Substring expected in the response body")
	fs.Parse(args[1:])
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: crabbro verify replay <request-id>")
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
		return fmt.Errorf("usage: crabbro history <status|prune>")
	}
	switch args[0] {
	case "status":
		return printAPI(cfg, http.MethodGet, "/v1/history", nil)
	case "prune":
		return printAPI(cfg, http.MethodPost, "/v1/history/prune", nil)
	default:
		return fmt.Errorf("unknown history command: %s", args[0])
	}
}

func cmdDecision(cfg *clientConfig, args []string) error {
	if len(args) > 0 && args[0] != "status" {
		return fmt.Errorf("usage: crabbro decision status")
	}
	return printAPI(cfg, http.MethodGet, "/v1/decision", nil)
}

func printAPI(cfg *clientConfig, method, path string, body io.Reader) error {
	resp, err := doRequest(cfg, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	fmt.Println(strings.TrimSpace(string(raw)))
	return nil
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
