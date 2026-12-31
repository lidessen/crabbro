package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

type helpFlagDoc struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Default     any    `json:"default"`
	Description string `json:"description"`
}

type helpArgDoc struct {
	Name string `json:"name"`
}

type helpCmdDoc struct {
	Path      []string        `json:"path"`
	Args      []helpArgDoc    `json:"args"`
	Flags     []helpFlagDoc   `json:"flags"`
	Aliases   []string        `json:"aliases"`
	ExitCodes json.RawMessage `json:"exit_codes"`
}

func TestHelpJSONMachineContractAccuracy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	res := runCLI(t, []string{"help", "--json"}, "", nil)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("help --json exit=%d stderr=%q", res.code, res.stderr)
	}
	var root struct {
		OK   bool `json:"ok"`
		Data struct {
			Commands          []helpCmdDoc      `json:"commands"`
			GlobalExitCodes   map[string]string `json:"global_exit_codes"`
			ExitCodes         json.RawMessage   `json:"exit_codes"`
			GlobalFlagDetails []helpFlagDoc     `json:"global_flag_details"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &root); err != nil {
		t.Fatalf("help --json invalid: %v\n%s", err, res.stdout)
	}
	if !root.OK {
		t.Fatalf("help --json ok=false")
	}
	if len(root.Data.ExitCodes) != 0 {
		t.Fatalf("root exit_codes must use a distinct field name from command exit_codes; got %s", root.Data.ExitCodes)
	}
	if len(root.Data.GlobalExitCodes) == 0 {
		t.Fatalf("root missing global_exit_codes")
	}
	for _, f := range root.Data.GlobalFlagDetails {
		if strings.TrimSpace(f.Description) == "" {
			t.Fatalf("global flag %s has empty description", f.Name)
		}
	}

	byPath := map[string]helpCmdDoc{}
	for _, cmd := range root.Data.Commands {
		path := strings.Join(cmd.Path, " ")
		byPath[path] = cmd
		if len(cmd.ExitCodes) == 0 || strings.TrimSpace(string(cmd.ExitCodes))[0] != '[' {
			t.Fatalf("%s exit_codes must be a JSON array, got %s", path, cmd.ExitCodes)
		}
		for _, f := range cmd.Flags {
			if strings.TrimSpace(f.Description) == "" {
				t.Fatalf("%s flag %s has empty description", path, f.Name)
			}
		}
	}
	if _, ok := byPath["requests search"]; ok {
		t.Fatal("requests search must be an alias, not a separate command node")
	}
	if _, ok := byPath["requests show"]; ok {
		t.Fatal("requests show must be an alias, not a separate command node")
	}

	wantAliases := map[string][]string{
		"requests list":        {"search"},
		"requests get":         {"show"},
		"config list":          {"ls"},
		"gateway token":        {"tokens"},
		"gateway token list":   {"ls"},
		"gateway token show":   {"get"},
		"gateway token create": {"add"},
		"gateway token update": {"edit"},
		"gateway token revoke": {"delete", "rm"},
		"gateway lan on":       {"enable"},
		"gateway lan off":      {"disable"},
	}
	for path, want := range wantAliases {
		cmd, ok := byPath[path]
		if !ok {
			t.Fatalf("missing command %q in help --json", path)
		}
		if strings.Join(cmd.Aliases, ",") != strings.Join(want, ",") {
			t.Fatalf("%s aliases = %v, want %v", path, cmd.Aliases, want)
		}
	}

	argNames := func(path string) []string {
		cmd, ok := byPath[path]
		if !ok {
			t.Fatalf("missing command %q", path)
		}
		out := make([]string, 0, len(cmd.Args))
		for _, a := range cmd.Args {
			out = append(out, a.Name)
		}
		return out
	}
	if got := strings.Join(argNames("rules test"), ","); got != "file" {
		t.Fatalf("rules test args = %q, want only positional file (--fixture <name> must be skipped)", got)
	}
	if got := argNames("gateway preview"); len(got) != 0 {
		t.Fatalf("gateway preview args = %v, want none (--model <model> must be skipped)", got)
	}
	if got := strings.Join(argNames("plugin invoke"), ","); got != "plugin,instance,tool" {
		t.Fatalf("plugin invoke args = %q, want plugin,instance,tool (--arguments <json> must be skipped)", got)
	}

	flagOf := func(path, name string) helpFlagDoc {
		cmd, ok := byPath[path]
		if !ok {
			t.Fatalf("missing command %q", path)
		}
		for _, f := range cmd.Flags {
			if f.Name == name {
				return f
			}
		}
		t.Fatalf("%s missing flag %s", path, name)
		return helpFlagDoc{}
	}
	if f := flagOf("requests list", "--limit"); f.Type != "integer" || f.Default != float64(shared.DefaultRequestsListLimit) {
		t.Fatalf("requests list --limit = %+v", f)
	}
	if f := flagOf("gateway quotas reset-history", "--limit"); f.Type != "integer" || f.Default != float64(0) {
		t.Fatalf("gateway quotas reset-history --limit = %+v", f)
	}
	if f := flagOf("gateway token create", "--limit"); f.Type != "string" {
		t.Fatalf("gateway token create --limit type = %q, want string", f.Type)
	}
	if f := flagOf("rules draft", "--apply"); f.Type != "bool" || f.Default != false {
		t.Fatalf("rules draft --apply = %+v", f)
	}
	if f := flagOf("rules from", "--apply"); f.Type != "bool" || f.Default != true {
		t.Fatalf("rules from --apply = %+v", f)
	}
	if f := flagOf("plugin list", "--format"); f.Default != "all" {
		t.Fatalf("plugin list --format = %+v", f)
	}
	if f := flagOf("plugin install", "--format"); f.Default != "native" {
		t.Fatalf("plugin install --format = %+v", f)
	}
	if f := flagOf("plugin install", "--enable"); f.Default != true {
		t.Fatalf("plugin install --enable = %+v", f)
	}
	if f := flagOf("gateway usage", "--window"); f.Default != "24h" {
		t.Fatalf("gateway usage --window = %+v", f)
	}
	if f := flagOf("gateway preview", "--protocol"); f.Default != "anthropic" {
		t.Fatalf("gateway preview --protocol = %+v", f)
	}

	// Command-level help --json keeps exit_codes as an array and resolves
	// aliases to the canonical command.
	cmdRes := runCLI(t, []string{"--json", "help", "requests", "search"}, "", nil)
	if cmdRes.code != 0 {
		t.Fatalf("help alias exit=%d stderr=%q", cmdRes.code, cmdRes.stderr)
	}
	var cdoc struct {
		OK   bool `json:"ok"`
		Data struct {
			Path            []string          `json:"path"`
			Aliases         []string          `json:"aliases"`
			ExitCodes       json.RawMessage   `json:"exit_codes"`
			GlobalExitCodes map[string]string `json:"global_exit_codes"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(cmdRes.stdout), &cdoc); err != nil {
		t.Fatalf("command help --json invalid: %v\n%s", err, cmdRes.stdout)
	}
	if strings.Join(cdoc.Data.Path, " ") != "requests list" {
		t.Fatalf("alias help path = %v, want canonical requests list", cdoc.Data.Path)
	}
	if strings.Join(cdoc.Data.Aliases, ",") != "search" {
		t.Fatalf("alias help aliases = %v", cdoc.Data.Aliases)
	}
	if strings.TrimSpace(string(cdoc.Data.ExitCodes)) == "" || strings.TrimSpace(string(cdoc.Data.ExitCodes))[0] != '[' {
		t.Fatalf("command exit_codes is not an array: %s", cdoc.Data.ExitCodes)
	}
	if len(cdoc.Data.GlobalExitCodes) == 0 {
		t.Fatalf("command help --json missing global_exit_codes")
	}
}

func TestRequestsJSONRecursiveRedaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	summary := shared.RequestSummary{
		ID:           "req_1",
		Method:       "POST",
		URL:          "https://user:pass@example.test/login?token=supersecret123&keep=yes",
		Status:       200,
		Tags:         []string{"safe", "token=tagsecret123", "Authorization: Bearer tagbearer123"},
		InitiatorURL: "https://example.test/app?api_key=badkey123",
		ResourceType: "xhr",
		WebSocketMessages: []shared.WebSocketMessage{{
			Direction:      "out",
			PayloadPreview: `{"authorization":"Bearer wstoken123","password":"wspass123","url":"https://u:p@x.test/?api_key=wsquery123","note":"ok"}`,
		}},
	}
	detail := shared.RequestDetailResponse{
		Request: shared.Request{
			ID:           "req_1",
			Method:       "POST",
			URL:          "https://user:pass@example.test/login?token=supersecret123&keep=yes",
			OriginalURL:  "https://user:pass@example.test/orig?api_key=origkey123",
			EffectiveURL: "https://example.test/eff?token=efftoken123",
			Query:        "token=querysecret123&keep=yes",
			Tags:         []string{"safe", "token=tagsecret123"},
			Attribution: &shared.Attribution{
				InitiatorURL: "https://example.test/page?api_key=attrkey123&keep=1",
				PageURL:      "https://user:pass@example.test/p?token=pagekey123",
				Origin:       "https://orig-user:orig-pass@origin.test?secret=origsecret123",
				ResourceType: "document",
			},
			RequestHeaders:  shared.Headers{"X-Api-Key": "headersecret123", "X-Safe": "kept", "Authorization": "Bearer headertoken123"},
			ResponseHeaders: shared.Headers{"Set-Cookie": "session=responsecookie123", "X-Safe": "kept"},
			RequestHeaderList: []shared.HeaderField{
				{Name: "X-Custom-Token", Values: []string{"customtoken123"}},
				{Name: "X-Safe", Values: []string{"header keep"}},
			},
			ResponseHeaderList: []shared.HeaderField{
				{Name: "X-Auth-Token", Values: []string{"responsetoken123"}},
			},
			RuleTrace: []shared.RuleTrace{{RuleID: "rule_1", Error: "Authorization: Bearer ruletoken123"}},
			WebSocketMessages: []shared.WebSocketMessage{{
				PayloadPreview: `{"token":"wspayload123","note":"ws ok"}`,
			}},
		},
		Body:         ptrString(`{"password":"bodypass123","note":"body ok"} Authorization: Bearer bodytoken123`),
		ResponseBody: ptrString("Cookie: session=responsecookie123\nsafe line"),
		Headers:      &shared.Headers{"Set-Cookie": "session=topcookie123", "X-Safe": "top keep"},
	}

	secrets := []string{
		"user:pass", "supersecret123", "badkey123", "tagsecret123", "tagbearer123",
		"wstoken123", "wspass123", "wsquery123", "u:p",
		"origkey123", "efftoken123", "querysecret123", "attrkey123", "pagekey123",
		"origsecret123", "orig-pass", "orig-user", "headersecret123", "headertoken123",
		"responsecookie123", "customtoken123", "responsetoken123", "ruletoken123",
		"wspayload123", "bodypass123", "bodytoken123", "topcookie123",
		"session=topcookie123", "session=responsecookie123",
	}

	// Direct helpers must redact the structs in place.
	listResp := shared.ListRequestsResponse{Requests: []shared.RequestSummary{summary}, Truncated: false}
	redactRequestSummaryJSON(&listResp.Requests[0])
	var listBuf bytes.Buffer
	enc := json.NewEncoder(&listBuf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(listResp); err != nil {
		t.Fatal(err)
	}
	redactRequestDetailJSON(&detail)
	var detailBuf bytes.Buffer
	denc := json.NewEncoder(&detailBuf)
	denc.SetIndent("", "  ")
	if err := denc.Encode(detail); err != nil {
		t.Fatal(err)
	}

	// CLI output for both list and get must be clean too.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/requests":
			_ = json.NewEncoder(w).Encode(shared.ListRequestsResponse{Requests: []shared.RequestSummary{summary}})
		case "/v1/requests/req_1":
			_ = json.NewEncoder(w).Encode(detail)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	cliList := runCLI(t, []string{"--tcp-addr", addr, "requests", "list"}, "", nil)
	if cliList.code != 0 {
		t.Fatalf("requests list exit=%d stderr=%q", cliList.code, cliList.stderr)
	}
	cliGet := runCLI(t, []string{"--tcp-addr", addr, "requests", "get", "req_1"}, "", nil)
	if cliGet.code != 0 {
		t.Fatalf("requests get exit=%d stderr=%q", cliGet.code, cliGet.stderr)
	}
	for name, raw := range map[string]string{
		"list direct":   listBuf.String(),
		"detail direct": detailBuf.String(),
		"list cli":      cliList.stdout,
		"get cli":       cliGet.stdout,
	} {
		if !json.Valid([]byte(raw)) {
			t.Fatalf("%s output is not valid JSON: %s", name, raw)
		}
		for _, secret := range secrets {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s output leaked %q: %s", name, secret, raw)
			}
		}
	}
	for _, raw := range []string{listBuf.String(), cliList.stdout} {
		if !strings.Contains(raw, "keep=yes") || !strings.Contains(raw, "safe") {
			t.Fatalf("list output dropped safe values: %s", raw)
		}
	}
	for _, raw := range []string{detailBuf.String(), cliGet.stdout} {
		if !strings.Contains(raw, "keep=yes") || !strings.Contains(raw, "kept") || !strings.Contains(raw, "body ok") {
			t.Fatalf("detail output dropped safe values: %s", raw)
		}
	}
}

func ptrString(s string) *string { return &s }

func TestRequestsListPrettyTSVSingleEscaping(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rawURL := "https://example.test/path\nline\ttab\\slash?token=supersecret123&keep=yes"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(shared.ListRequestsResponse{Requests: []shared.RequestSummary{{
			ID:         "req_1",
			Method:     "GET",
			URL:        rawURL,
			Status:     200,
			DurationMs: 5,
		}}})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	res := runCLI(t, []string{"--tcp-addr", addr, "--pretty", "requests", "list"}, "", nil)
	if res.code != 0 {
		t.Fatalf("pretty list exit=%d stderr=%q", res.code, res.stderr)
	}
	if strings.Contains(res.stdout, "\x1b") || strings.Contains(res.stdout, "supersecret123") {
		t.Fatalf("pretty list leaked ANSI/credential: %q", res.stdout)
	}
	lines := strings.Split(strings.TrimSuffix(res.stdout, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected header + one TSV row, got %q", res.stdout)
	}
	row := lines[1]
	if strings.Count(row, "\t") != 4 {
		t.Fatalf("row is not a 5-column TSV record: %q", row)
	}
	if !strings.Contains(row, `path\nline\ttab\\slash`) {
		t.Fatalf("TSV field newline/tab/backslash escaping = %q", row)
	}
	if strings.Contains(row, `path\\nline`) {
		t.Fatalf("TSV field was double-escaped: %q", row)
	}
	if !strings.Contains(row, "keep=yes") || !strings.Contains(row, "token=[REDACTED]") {
		t.Fatalf("TSV field missing sanitized URL content: %q", row)
	}
}

func TestGatewayHumanOutputsSanitizeAndDegradeToTSV(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now().UTC()
	evilPrefix := "cb_gw_\x1b[31mabc\x1b[0m"
	evilDesc := "line1\nline2\tAuthorization: Bearer tokdesc123\x1b[31mred"
	detail := shared.GatewayTokenSummary{
		ID:          "tok\tid",
		Prefix:      evilPrefix,
		Description: evilDesc,
		Enabled:     true,
		AllowPlans:  []string{"plan\x1b[31m"},
		CreatedAt:   now,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/gateway/tokens":
			_ = json.NewEncoder(w).Encode(shared.GatewayTokenListResponse{Tokens: []shared.GatewayTokenSummary{detail}})
		case "/v1/gateway/tokens/tok\tid":
			_ = json.NewEncoder(w).Encode(detail)
		case "/v1/gateway/routes":
			_ = json.NewEncoder(w).Encode(shared.GatewayRouteListResponse{Routes: []shared.GatewayRouteStatus{{
				ID:      "rt\x1b[31m1",
				Family:  "fam\nily",
				Preset:  "pre\tset",
				Enabled: true,
				Models:  []string{"m1\x1b[0m"},
				Targets: []shared.GatewayRouteTargetStatus{{Plan: "plan\r1", Model: "model\t1"}},
			}}})
		case "/v1/gateway/usage":
			_ = json.NewEncoder(w).Encode(shared.GatewayUsageResponse{
				Window: "24h",
				Totals: shared.GatewayUsageBucket{Requests: 1, Errors: 0, Retries: 0},
				Buckets: []shared.GatewayUsageBucket{{
					Plan: "plan\x1b[31m\nx", Model: "model\ttab", Requests: 1,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://"), Token: "t", Pretty: true}

	var listBuf bytes.Buffer
	if err := gatewayTokensCmdTo(cfg, []string{"list"}, &listBuf); err != nil {
		t.Fatalf("token list: %v", err)
	}
	listOut := listBuf.String()
	if strings.Contains(listOut, "\x1b") || strings.Contains(listOut, "tokdesc123") {
		t.Fatalf("token list leaked ANSI/credential: %q", listOut)
	}
	if !strings.Contains(listOut, "ID\tPREFIX\tSTATUS\tSCOPE\tLIMITS\tEXPIRES\tLAST USED\tDESCRIPTION\n") {
		t.Fatalf("token list did not degrade to TSV header: %q", listOut)
	}
	if !strings.Contains(listOut, `line1\nline2\tAuthorization: [REDACTED]`) {
		t.Fatalf("token list description escaping/redaction = %q", listOut)
	}

	var showBuf bytes.Buffer
	if err := gatewayTokensCmdTo(cfg, []string{"show", "tok\tid"}, &showBuf); err != nil {
		t.Fatalf("token show: %v", err)
	}
	showOut := showBuf.String()
	if strings.Contains(showOut, "\x1b") || strings.Contains(showOut, "tokdesc123") {
		t.Fatalf("token show leaked ANSI/credential: %q", showOut)
	}
	if !strings.Contains(showOut, "FIELD\tVALUE\n") || !strings.Contains(showOut, "DESCRIPTION\t") {
		t.Fatalf("token detail did not use TSV table: %q", showOut)
	}
	if !strings.Contains(showOut, `line1\nline2\tAuthorization: [REDACTED]`) {
		t.Fatalf("token detail description escaping/redaction = %q", showOut)
	}

	routesOut := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"routes", "--pretty"}); err != nil {
			t.Errorf("gateway routes: %v", err)
		}
	})
	if strings.Contains(routesOut, "\x1b") || strings.Contains(routesOut, "\r") {
		t.Fatalf("gateway routes leaked ANSI/CR: %q", routesOut)
	}
	if !strings.Contains(routesOut, "ID\tFAMILY\tPRESET\tENABLED\tMODELS\tTARGETS\n") {
		t.Fatalf("gateway routes did not degrade to TSV: %q", routesOut)
	}
	if !strings.Contains(routesOut, `fam\nily`) || !strings.Contains(routesOut, `pre\tset`) || !strings.Contains(routesOut, `plan\r1`) {
		t.Fatalf("gateway routes escaping = %q", routesOut)
	}

	usageOut := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"usage", "--pretty"}); err != nil {
			t.Errorf("gateway usage: %v", err)
		}
	})
	if strings.Contains(usageOut, "\x1b") {
		t.Fatalf("gateway usage leaked ANSI: %q", usageOut)
	}
	if !strings.Contains(usageOut, "WINDOW\tSCOPE\tPLAN\tMODEL") {
		t.Fatalf("gateway usage did not degrade to TSV: %q", usageOut)
	}
	if !strings.Contains(usageOut, `plan\nx`) || !strings.Contains(usageOut, `model\ttab`) {
		t.Fatalf("gateway usage escaping = %q", usageOut)
	}
}

func TestScanGlobalsDoesNotReadEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv(shared.EnvHome, home)
	t.Setenv("HOME", t.TempDir())
	opts, rest, err := scanGlobals([]string{"status"})
	if err != nil {
		t.Fatalf("scanGlobals: %v", err)
	}
	if len(rest) != 1 || rest[0] != "status" {
		t.Fatalf("scanGlobals rest = %v", rest)
	}
	if opts.udsPath != "" {
		t.Fatalf("stage-1 scanGlobals resolved a default UDS path from environment: %q", opts.udsPath)
	}
	opts, _, err = scanGlobals([]string{"--uds-path", "/explicit/sock", "status"})
	if err != nil || opts.udsPath != "/explicit/sock" || !opts.udsExplicit {
		t.Fatalf("explicit --uds-path = %+v err=%v", opts, err)
	}
}

func TestRequestsListChecksHTTPStatusBeforeDecode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not-json\x1b[31mboo")
	}))
	defer srv.Close()
	cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://")}
	err := cmdRequestsList(cfg, nil)
	if err == nil {
		t.Fatal("expected API error")
	}
	if !strings.Contains(err.Error(), "API error (503)") {
		t.Fatalf("error = %v, want API error (503)", err)
	}
	if strings.Contains(err.Error(), "decode") {
		t.Fatalf("status error was masked as decode failure: %v", err)
	}
	if strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("status error leaked ANSI: %v", err)
	}
}

func TestListenCleanEOFEmitsResultRecord(t *testing.T) {
	events := make(chan api.Event, 1)
	events <- api.Event{ID: 3, Type: api.EventRequestStarted, RequestID: "req_1"}
	close(events)
	errs := make(chan error)
	close(errs)
	var out bytes.Buffer
	count, err := drainListenEvents(events, errs, &out)
	if err != nil {
		t.Fatalf("clean stream end reported error: %v", err)
	}
	if count != 1 {
		t.Fatalf("event count = %d, want 1", count)
	}
	if err := writeNDJSONResult(&out, map[string]any{"events": count}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("records = %q", out.String())
	}
	var eventRec struct {
		Type string `json:"type"`
		OK   bool   `json:"ok"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &eventRec); err != nil || eventRec.Type != "event" || !eventRec.OK {
		t.Fatalf("event record = %v %q", err, lines[0])
	}
	var resultRec struct {
		Type string         `json:"type"`
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &resultRec); err != nil || resultRec.Type != "result" || !resultRec.OK || resultRec.Data["events"] != float64(1) {
		t.Fatalf("result record = %v %q", err, lines[1])
	}

	// A stream error must be returned instead of a clean end.
	failingEvents := make(chan api.Event)
	close(failingEvents)
	failingErrs := make(chan error, 1)
	failingErrs <- io.ErrUnexpectedEOF
	close(failingErrs)
	if _, err := drainListenEvents(failingEvents, failingErrs, &bytes.Buffer{}); err == nil {
		t.Fatal("drainListenEvents swallowed a terminal stream error")
	}
}
