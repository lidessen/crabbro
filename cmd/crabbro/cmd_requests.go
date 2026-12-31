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

	"github.com/lidessen/crabbro/internal/scrub"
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
// requests with bounded default output and cursor pagination.
func cmdRequestsList(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("requests list", flag.ContinueOnError)
	since := fs.String("since", "", "Cursor, RFC3339 time, or duration (e.g., '5m', '1h')")
	cursor := fs.String("cursor", "", "Pagination cursor returned by a previous page (alias of --since)")
	limit := fs.Int("limit", shared.DefaultRequestsListLimit, fmt.Sprintf("Maximum number of results (default %d)", shared.DefaultRequestsListLimit))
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
	if *limit < 1 {
		return usageErrorf("usage.invalid_value", "--limit must be a positive integer")
	}
	if strings.TrimSpace(*since) != "" && strings.TrimSpace(*cursor) != "" && strings.TrimSpace(*since) != strings.TrimSpace(*cursor) {
		return usageErrorf("usage.invalid_arguments", "specify only one of --since or --cursor")
	}
	cursorValue := strings.TrimSpace(*since)
	if cursorValue == "" {
		cursorValue = strings.TrimSpace(*cursor)
	}
	usePretty := cfg.isPretty(*pretty)
	path := "/v1/requests"
	params := []string{}
	if cursorValue != "" {
		params = append(params, "since="+url.QueryEscape(cursorValue))
	}
	params = append(params, fmt.Sprintf("limit=%d", *limit))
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
	if listResp.NextCursor == "" && listResp.NextCursorValue != nil {
		listResp.NextCursor = *listResp.NextCursorValue
	}
	if listResp.NextCursor != "" {
		v := listResp.NextCursor
		listResp.NextCursorValue = &v
		listResp.Truncated = true
	}

	if usePretty {
		if len(listResp.Requests) == 0 {
			fmt.Fprintln(cmdStdout(), "No requests captured.")
			return nil
		}
		rows := make([][]string, 0, len(listResp.Requests))
		for _, req := range listResp.Requests {
			rows = append(rows, []string{
				string(req.ID),
				req.Method,
				humanURL(req.URL),
				fmt.Sprintf("%d", req.Status),
				fmt.Sprintf("%dms", req.DurationMs),
			})
		}
		if err := writeHumanTable(cmdStdout(), []string{"ID", "METHOD", "URL", "STATUS", "DURATION"}, rows); err != nil {
			return err
		}
		if listResp.NextCursor != "" {
			fmt.Fprintf(cmdStderr(), "output truncated: showing %d requests; next: --cursor %s (alias --since %s)\n", len(listResp.Requests), humanText(listResp.NextCursor), humanText(listResp.NextCursor))
		}
		return nil
	}
	for i := range listResp.Requests {
		redactRequestSummaryJSON(&listResp.Requests[i])
	}
	enc := json.NewEncoder(cmdStdout())
	enc.SetIndent("", "  ")
	enc.Encode(listResp)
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
		return fmt.Errorf("API error (%d): %s", resp.StatusCode, humanText(string(body)))
	}

	var detailResp shared.RequestDetailResponse
	if err := json.NewDecoder(resp.Body).Decode(&detailResp); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if usePretty {
		req := detailResp.Request
		fmt.Fprintf(cmdStdout(), "ID:        %s\n", humanText(string(req.ID)))
		fmt.Fprintf(cmdStdout(), "Started:   %s\n", req.StartedAt.Format(time.RFC3339))
		if req.CompletedAt != nil {
			fmt.Fprintf(cmdStdout(), "Completed: %s\n", req.CompletedAt.Format(time.RFC3339))
		}
		fmt.Fprintf(cmdStdout(), "Method:    %s\n", humanText(req.Method))
		fmt.Fprintf(cmdStdout(), "URL:       %s\n", humanURL(req.URL))
		if req.Status > 0 {
			fmt.Fprintf(cmdStdout(), "Status:    %d\n", req.Status)
		}
		if req.DurationMs > 0 {
			fmt.Fprintf(cmdStdout(), "Duration:  %dms\n", req.DurationMs)
		}
		fmt.Fprintf(cmdStdout(), "Client:    %s\n", humanText(req.ClientAddr))
		if len(req.Tags) > 0 {
			tags := make([]string, len(req.Tags))
			for i, tag := range req.Tags {
				tags[i] = humanText(tag)
			}
			fmt.Fprintf(cmdStdout(), "Tags:      %s\n", strings.Join(tags, ", "))
		}
		if len(req.RuleTrace) > 0 {
			fmt.Fprintln(cmdStdout(), "Rule Traces:")
			for _, trace := range req.RuleTrace {
				fmt.Fprintf(cmdStdout(), "  Rule %s: matched=%v, duration=%dms\n", humanText(string(trace.RuleID)), trace.Matched, trace.DurationMs)
				if trace.Error != "" {
					fmt.Fprintf(cmdStdout(), "    Error: %s\n", humanText(trace.Error))
				}
			}
		}
		if detailResp.Body != nil {
			fmt.Fprintf(cmdStdout(), "Body:\n%s\n", humanBlock(*detailResp.Body))
		}
		if detailResp.ResponseBody != nil {
			fmt.Fprintf(cmdStdout(), "Response Body:\n%s\n", humanBlock(*detailResp.ResponseBody))
		}
	} else {
		redactRequestDetailJSON(&detailResp)
		enc := json.NewEncoder(cmdStdout())
		enc.SetIndent("", "  ")
		enc.Encode(detailResp)
	}
	return nil
}

func redactRequestSummaryJSON(sum *shared.RequestSummary) {
	if sum == nil {
		return
	}
	sum.URL = scrub.RedactPatterns(scrub.ScrubURL(sum.URL))
	sum.InitiatorURL = scrub.RedactPatterns(scrub.ScrubURL(sum.InitiatorURL))
}

func redactRequestDetailJSON(resp *shared.RequestDetailResponse) {
	if resp == nil {
		return
	}
	req := &resp.Request
	req.URL = scrub.RedactPatterns(scrub.ScrubURL(req.URL))
	req.OriginalURL = scrub.RedactPatterns(scrub.ScrubURL(req.OriginalURL))
	req.EffectiveURL = scrub.RedactPatterns(scrub.ScrubURL(req.EffectiveURL))
	req.Query = scrub.RedactPatterns(req.Query)
	req.RequestHeaders = redactHeadersMap(req.RequestHeaders)
	req.ResponseHeaders = redactHeadersMap(req.ResponseHeaders)
	for i := range req.RequestHeaderList {
		for j := range req.RequestHeaderList[i].Values {
			req.RequestHeaderList[i].Values[j] = redactHeaderValue(req.RequestHeaderList[i].Name, req.RequestHeaderList[i].Values[j])
		}
	}
	for i := range req.ResponseHeaderList {
		for j := range req.ResponseHeaderList[i].Values {
			req.ResponseHeaderList[i].Values[j] = redactHeaderValue(req.ResponseHeaderList[i].Name, req.ResponseHeaderList[i].Values[j])
		}
	}
	for i := range req.RuleTrace {
		req.RuleTrace[i].Error = scrub.RedactPatterns(req.RuleTrace[i].Error)
	}
	if resp.Body != nil {
		v := scrub.RedactPatterns(*resp.Body)
		resp.Body = &v
	}
	if resp.ResponseBody != nil {
		v := scrub.RedactPatterns(*resp.ResponseBody)
		resp.ResponseBody = &v
	}
	if resp.Headers != nil {
		redacted := redactHeadersMap(*resp.Headers)
		resp.Headers = &redacted
	}
}

func redactHeadersMap(in shared.Headers) shared.Headers {
	if in == nil {
		return nil
	}
	out := make(shared.Headers, len(in))
	for k, v := range in {
		out[k] = redactHeaderValue(k, v)
	}
	return out
}
