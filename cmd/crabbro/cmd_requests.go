package main

import (
	"bytes"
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
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return fmt.Errorf("API error (%d): %s", resp.StatusCode, humanText(string(body)))
	}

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
				redactURLValue(req.URL),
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

// redactRequestSummaryJSON recursively redacts every string in a request
// summary before it is rendered as JSON.
func redactRequestSummaryJSON(sum *shared.RequestSummary) {
	redactStructInPlace(sum)
}

// redactRequestDetailJSON recursively redacts every string in a request
// detail payload before it is rendered as JSON. This covers attribution URLs,
// WebSocket previews, tags, headers, bodies, and any other nested field.
func redactRequestDetailJSON(resp *shared.RequestDetailResponse) {
	redactStructInPlace(resp)
}

func redactStructInPlace(out any) {
	if out == nil {
		return
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return
	}
	redacted := redactJSONValueAt("", doc)
	b, err := json.Marshal(redacted)
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, out)
}

// redactJSONValueAt recursively redacts JSON-like values without changing
// container shapes. key carries the enclosing field name so credential-bearing
// maps and URL-bearing fields can be treated appropriately.
func redactJSONValueAt(key string, v any) any {
	switch t := v.(type) {
	case string:
		if isSensitiveCredentialKey(key) {
			if strings.TrimSpace(t) == "" {
				return t
			}
			return scrub.RedactedPlaceholder
		}
		return scrub.RedactPatterns(t)
	case []string:
		out := make([]string, len(t))
		for i, item := range t {
			out[i] = redactJSONValueAt(key, item).(string)
		}
		return out
	case []any:
		headerList := isHeaderListKey(key)
		out := make([]any, len(t))
		for i, item := range t {
			if headerList {
				if m, ok := item.(map[string]any); ok {
					out[i] = redactHeaderFieldObject(m)
					continue
				}
			}
			out[i] = redactJSONValueAt(key, item)
		}
		return out
	case map[string]any:
		if isHeaderListKey(key) || hasHeaderFieldShape(t) {
			return redactHeaderFieldObject(t)
		}
		isHeaders := isHeaderMapKey(key)
		out := make(map[string]any, len(t))
		for k, item := range t {
			switch {
			case isHeaders:
				out[k] = redactHeaderMapEntry(k, item)
			case isSensitiveCredentialKey(k):
				out[k] = redactSensitiveValue(item)
			default:
				out[k] = redactJSONValueAt(k, item)
			}
		}
		return out
	default:
		return v
	}
}

func isHeaderListKey(key string) bool {
	k := normalizeJSONKey(key)
	return k == "requestheaderlist" || k == "responseheaderlist"
}

func isHeaderMapKey(key string) bool {
	k := normalizeJSONKey(key)
	return k == "headers" || k == "requestheaders" || k == "responseheaders"
}

func hasHeaderFieldShape(m map[string]any) bool {
	if _, ok := m["name"].(string); !ok {
		return false
	}
	_, ok := m["values"]
	return ok
}

func redactHeaderFieldObject(m map[string]any) map[string]any {
	name, _ := m["name"].(string)
	out := make(map[string]any, len(m))
	for k, item := range m {
		if k == "values" {
			out[k] = redactHeaderValues(name, item)
			continue
		}
		out[k] = redactJSONValueAt(k, item)
	}
	return out
}

func redactHeaderValues(name string, v any) any {
	switch t := v.(type) {
	case string:
		return redactHeaderValue(name, t)
	case []string:
		out := make([]string, len(t))
		for i, item := range t {
			out[i] = redactHeaderValue(name, item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			if s, ok := item.(string); ok {
				out[i] = redactHeaderValue(name, s)
			} else {
				out[i] = redactJSONValueAt("", item)
			}
		}
		return out
	default:
		return redactJSONValueAt(name, v)
	}
}

func redactHeaderMapEntry(name string, v any) any {
	switch t := v.(type) {
	case string:
		return redactHeaderValue(name, t)
	case []string:
		out := make([]string, len(t))
		for i, item := range t {
			out[i] = redactHeaderValue(name, item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			if s, ok := item.(string); ok {
				out[i] = redactHeaderValue(name, s)
			} else {
				out[i] = redactJSONValueAt("", item)
			}
		}
		return out
	default:
		return redactJSONValueAt(name, v)
	}
}

func redactSensitiveValue(v any) any {
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return t
		}
		return scrub.RedactedPlaceholder
	case []string:
		out := make([]string, len(t))
		for i, item := range t {
			if strings.TrimSpace(item) == "" {
				out[i] = item
			} else {
				out[i] = scrub.RedactedPlaceholder
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = redactSensitiveValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = redactSensitiveValue(item)
		}
		return out
	default:
		return v
	}
}

// isSensitiveCredentialKey reports whether a JSON field name denotes a
// credential whose entire value should be replaced.
func isSensitiveCredentialKey(key string) bool {
	switch normalizeJSONKey(key) {
	case "authorization", "proxyauthorization", "cookie", "setcookie",
		"xapikey", "xgoogapikey", "xauthtoken", "xsessiontoken", "xcsrftoken",
		"apikey", "password", "passwd", "pwd", "secret", "clientsecret",
		"token", "accesstoken", "refreshtoken", "idtoken", "authtoken",
		"sessiontoken", "csrftoken", "credential", "credentials":
		return true
	}
	return false
}

func normalizeJSONKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "_", "")
	key = strings.ReplaceAll(key, "-", "")
	return key
}
