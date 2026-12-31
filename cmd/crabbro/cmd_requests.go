package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

// cmdRequests dispatches to request subcommands.
func cmdRequests(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro requests <list|get> [options]")
	}

	sub := args[0]
	switch sub {
	case "list", "search":
		return cmdRequestsList(cfg, args[1:])
	case "get", "show":
		return cmdRequestsGet(cfg, args[1:])
	default:
		return unknownCommandError("requests", sub, []string{"list", "search", "get", "show"})
	}
}

// cmdRequestsList implements "requests list", querying the daemon for captured
// requests with optional filtering by time and count.
func cmdRequestsList(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("requests list", flag.ContinueOnError)
	since := fs.String("since", "", "Cursor, RFC3339 time, or duration (e.g., '5m', '1h')")
	limit := fs.Int("limit", 0, "Maximum number of results")
	method := fs.String("method", "", "Filter by HTTP method")
	host := fs.String("host", "", "Filter by host substring")
	pathFilter := fs.String("path", "", "Filter by path prefix")
	status := fs.Int("status", 0, "Filter by response status")
	query := fs.String("query", "", "Substring match on method or URL")
	tag := fs.String("tag", "", "Filter by tag")
	session := fs.String("session", "", "Filter by recording session id")
	typ := fs.String("type", "", "Filter by resource type (xhr, script, image, ...)")
	initiator := fs.String("initiator", "", "Filter by initiator URL")
	kind := fs.String("kind", "", "Filter by data plane (proxy, gateway)")
	clientFilter := fs.String("client", "", "Filter by client ID or name")
	all := fs.Bool("all", false, "Include exchanges hidden by the current scope")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro requests list [options]")
	}
	usePretty := cfg.isPretty(*pretty)
	path := "/v1/requests"
	params := []string{}
	if *since != "" {
		params = append(params, fmt.Sprintf("since=%s", url.QueryEscape(*since)))
	}
	if *limit > 0 {
		params = append(params, fmt.Sprintf("limit=%d", *limit))
	}
	if *method != "" {
		params = append(params, "method="+*method)
	}
	if *host != "" {
		params = append(params, "host="+*host)
	}
	if *pathFilter != "" {
		params = append(params, "path="+*pathFilter)
	}
	if *status > 0 {
		params = append(params, fmt.Sprintf("status=%d", *status))
	}
	if *query != "" {
		params = append(params, "query="+*query)
	}
	if *tag != "" {
		params = append(params, "tag="+*tag)
	}
	if *session != "" {
		params = append(params, "session="+*session)
	}
	if *typ != "" {
		params = append(params, "type="+*typ)
	}
	if *initiator != "" {
		params = append(params, "initiator="+*initiator)
	}
	if *kind != "" {
		params = append(params, "kind="+*kind)
	}
	if *clientFilter != "" {
		params = append(params, "client="+*clientFilter)
	}
	if *all {
		params = append(params, "all=1")
	}
	if len(params) > 0 {
		path += "?" + strings.Join(params, "&")
	}

	resp, err := doRequest(cfg, "GET", path, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to daemon: %w", err)
	}
	defer resp.Body.Close()

	var listResp shared.ListRequestsResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if usePretty && len(listResp.Requests) > 0 {
		for _, req := range listResp.Requests {
			fmt.Fprintf(cmdStdout(), "%s %s %s (%d, %dms)\n", req.ID, req.Method, req.URL, req.Status, req.DurationMs)
		}
		if listResp.NextCursor != "" {
			fmt.Fprintf(cmdStdout(), "--- next cursor: %s ---\n", listResp.NextCursor)
		}
	} else {
		enc := json.NewEncoder(cmdStdout())
		enc.SetIndent("", "  ")
		enc.Encode(listResp)
	}
	return nil
}

// cmdRequestsGet implements "requests get <id>", fetching full details for a
// single captured request from the daemon.
func cmdRequestsGet(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("requests get", flag.ContinueOnError)
	include := fs.String("include", "", "Comma-separated: headers, body, rule-trace")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return usageErrorf("usage.missing_argument", "usage: crabbro requests get <id> [options]")
	}
	id := fs.Arg(0)
	usePretty := cfg.isPretty(*pretty)

	path := "/v1/requests/" + id
	if *include != "" {
		path += "?include=" + *include
	}

	resp, err := doRequest(cfg, "GET", path, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to daemon: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("request %s not found", id)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("API error (%d): %s", resp.StatusCode, string(body))
	}

	var detailResp shared.RequestDetailResponse
	if err := json.NewDecoder(resp.Body).Decode(&detailResp); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if usePretty {
		req := detailResp.Request
		fmt.Fprintf(cmdStdout(), "ID:        %s\n", req.ID)
		fmt.Fprintf(cmdStdout(), "Started:   %s\n", req.StartedAt.Format(time.RFC3339))
		if req.CompletedAt != nil {
			fmt.Fprintf(cmdStdout(), "Completed: %s\n", req.CompletedAt.Format(time.RFC3339))
		}
		fmt.Fprintf(cmdStdout(), "Method:    %s\n", req.Method)
		fmt.Fprintf(cmdStdout(), "URL:       %s\n", req.URL)
		if req.Status > 0 {
			fmt.Fprintf(cmdStdout(), "Status:    %d\n", req.Status)
		}
		if req.DurationMs > 0 {
			fmt.Fprintf(cmdStdout(), "Duration:  %dms\n", req.DurationMs)
		}
		fmt.Fprintf(cmdStdout(), "Client:    %s\n", req.ClientAddr)
		if len(req.Tags) > 0 {
			fmt.Fprintf(cmdStdout(), "Tags:      %s\n", strings.Join(req.Tags, ", "))
		}
		if len(req.RuleTrace) > 0 {
			fmt.Fprintln(cmdStdout(), "Rule Traces:")
			for _, trace := range req.RuleTrace {
				fmt.Fprintf(cmdStdout(), "  Rule %s: matched=%v, duration=%dms\n", trace.RuleID, trace.Matched, trace.DurationMs)
				if trace.Error != "" {
					fmt.Fprintf(cmdStdout(), "    Error: %s\n", trace.Error)
				}
			}
		}
		if detailResp.Body != nil {
			fmt.Fprintf(cmdStdout(), "Body:\n%s\n", *detailResp.Body)
		}
	} else {
		enc := json.NewEncoder(cmdStdout())
		enc.SetIndent("", "  ")
		enc.Encode(detailResp)
	}
	return nil
}
