package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/version"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestRequestsListBoundedPrettyReceiptAndJSONPagination(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var gotQuery url.Values
	next := "req_next"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/requests":
			gotQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(shared.ListRequestsResponse{
				Requests: []shared.RequestSummary{{
					ID:           "req_1",
					Method:       "POST",
					URL:          "https://user:pass@example.test/login?token=supersecret123&keep=yes",
					Status:       200,
					DurationMs:   12,
					InitiatorURL: "https://example.test/app?api_key=badkey123",
				}},
				NextCursor:      next,
				NextCursorValue: &next,
				Truncated:       true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	pretty := runCLI(t, []string{"--tcp-addr", addr, "--pretty", "requests", "list"}, "", nil)
	if pretty.code != 0 {
		t.Fatalf("pretty exit=%d stdout=%q stderr=%q", pretty.code, pretty.stdout, pretty.stderr)
	}
	if gotQuery.Get("limit") != "100" {
		t.Fatalf("requests list default limit query = %q, want 100", gotQuery.Get("limit"))
	}
	if strings.Contains(pretty.stdout, "supersecret123") || strings.Contains(pretty.stdout, "user:pass") || strings.Contains(pretty.stdout, "\x1b") {
		t.Fatalf("pretty output leaked credential/ANSI: %q", pretty.stdout)
	}
	if !strings.Contains(pretty.stdout, "keep=yes") || !strings.Contains(pretty.stdout, "req_1") {
		t.Fatalf("pretty output missing safe data: %q", pretty.stdout)
	}
	if strings.Contains(pretty.stdout, "output truncated") {
		t.Fatalf("pretty truncation receipt leaked into stdout: %q", pretty.stdout)
	}
	if !strings.Contains(pretty.stderr, "output truncated:") || !strings.Contains(pretty.stderr, next) || !strings.Contains(pretty.stderr, "--cursor") {
		t.Fatalf("pretty receipt missing next cursor in stderr: %q", pretty.stderr)
	}

	machine := runCLI(t, []string{"--tcp-addr", addr, "requests", "list"}, "", nil)
	if machine.code != 0 || machine.stderr != "" {
		t.Fatalf("json exit=%d stderr=%q", machine.code, machine.stderr)
	}
	var doc struct {
		Requests   []shared.RequestSummary `json:"requests"`
		Truncated  bool                    `json:"truncated"`
		NextCursor *string                 `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(machine.stdout), &doc); err != nil {
		t.Fatalf("json list invalid: %v\n%s", err, machine.stdout)
	}
	if !doc.Truncated || doc.NextCursor == nil || *doc.NextCursor != next {
		t.Fatalf("json pagination fields = %+v", doc)
	}
	if len(doc.Requests) != 1 || strings.Contains(machine.stdout, "supersecret123") || strings.Contains(machine.stdout, "user:pass") {
		t.Fatalf("json list leaked secret or missing request: %s", machine.stdout)
	}
}

func TestRequestsGetPrettyRedactsBodyAndTerminalSequences(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/requests/req_1" {
			http.NotFound(w, r)
			return
		}
		body := "{\"password\":\"hunter2\",\"note\":\"ok\"}\x1b[31m"
		respBody := "Authorization: Bearer abcdef123456\n<script>\x1b]8;;https://evil\x07"
		headers := shared.Headers{"X-Api-Key": "abcdef123456", "X-Safe": "kept"}
		_ = json.NewEncoder(w).Encode(shared.RequestDetailResponse{
			Request: shared.Request{
				ID:     "req_1",
				Method: "POST",
				URL:    "https://example.test/login?token=supersecret123&keep=yes",
			},
			Body:         &body,
			ResponseBody: &respBody,
			Headers:      &headers,
		})
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	res := runCLI(t, []string{"--tcp-addr", addr, "--pretty", "requests", "get", "req_1"}, "", nil)
	if res.code != 0 {
		t.Fatalf("pretty get exit=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	for _, secret := range []string{"hunter2", "abcdef123456", "supersecret123"} {
		if strings.Contains(res.stdout+res.stderr, secret) {
			t.Fatalf("pretty get leaked %q: stdout=%q stderr=%q", secret, res.stdout, res.stderr)
		}
	}
	if strings.Contains(res.stdout, "\x1b") || strings.Contains(res.stdout, "\x07") {
		t.Fatalf("pretty get leaked terminal control bytes: %q", res.stdout)
	}
	if !strings.Contains(res.stdout, "ok") || !strings.Contains(res.stdout, "keep=yes") {
		t.Fatalf("pretty get dropped safe data: %q", res.stdout)
	}

	jsonRes := runCLI(t, []string{"--tcp-addr", addr, "requests", "get", "req_1"}, "", nil)
	if jsonRes.code != 0 {
		t.Fatalf("json get exit=%d stderr=%q", jsonRes.code, jsonRes.stderr)
	}
	if strings.Contains(jsonRes.stdout, "hunter2") || strings.Contains(jsonRes.stdout, "abcdef123456") || strings.Contains(jsonRes.stdout, "supersecret123") {
		t.Fatalf("json get leaked credential: %s", jsonRes.stdout)
	}
	if !json.Valid([]byte(jsonRes.stdout)) {
		t.Fatalf("json get not valid JSON: %q", jsonRes.stdout)
	}
}

func TestConfigListPrettyTSVEscapingAndRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/settings" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(shared.SettingsResponse{
			Path: "/tmp/config.yaml",
			Settings: []shared.SettingEntry{{
				Key:         "proxy.addr",
				Type:        "string",
				ApplyMode:   "restart-required",
				Description: "HTTP forward proxy listen address",
				Value:       "line1\nline2\ttab\\slash\x1b[31mred\x1b[0m Authorization: Bearer abcdef123456",
				Default:     "127.0.0.1:23880",
				Source:      "env",
			}},
		})
	}))
	defer srv.Close()
	cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://"), Token: "t", Pretty: true}
	var buf bytes.Buffer
	if err := cmdConfigTo(cfg, []string{"list"}, &buf); err != nil {
		t.Fatalf("config list: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "\x1b") || strings.Contains(out, "abcdef123456") {
		t.Fatalf("config list leaked ANSI or credential: %q", out)
	}
	if strings.Count(strings.TrimSuffix(out, "\n"), "\n") != 1 {
		t.Fatalf("config list TSV row escaped newline failed (want header+1 row): %q", out)
	}
	if !strings.Contains(out, `line1\nline2\ttab\\slashred`) {
		t.Fatalf("config list TSV escaping = %q", out)
	}
}

func TestConfigPathHomeAndEnvPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv(shared.EnvHome, home)
	t.Setenv("HOME", t.TempDir())
	buf := bytes.Buffer{}
	if err := cmdConfigTo(&clientConfig{Pretty: true}, []string{"path"}, &buf); err == nil {
		if strings.TrimSpace(buf.String()) != settings.Path(home) {
			t.Fatalf("config path = %q, want %q", buf.String(), settings.Path(home))
		}
		_ = os.Remove(settings.Path(home))
	}
	loaded, err := settings.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	doc := loaded.File
	addr := "127.0.0.1:1111"
	doc.Proxy = &settings.ProxyFile{Addr: &addr}
	if _, err := settings.SaveFile(home, doc); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRABBRO_PROXY_ADDR", "127.0.0.1:2222")
	offline := &clientConfig{UDS: filepath.Join(home, "proxy.sock"), Pretty: true}
	buf.Reset()
	if err := cmdConfigTo(offline, []string{"get", "proxy.addr"}, &buf); err != nil {
		t.Fatalf("config get with env: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "127.0.0.1:2222" {
		t.Fatalf("env did not override config: %q", buf.String())
	}
	t.Setenv("CRABBRO_PROXY_ADDR", "not-an-address")
	buf.Reset()
	if err := cmdConfigTo(offline, []string{"get", "proxy.addr"}, &buf); err == nil {
		t.Fatalf("invalid env value should fail closed, got %q", buf.String())
	}
}

func TestHelpJSONAdvancedMachineContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	res := runCLI(t, []string{"help", "--json"}, "", nil)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("help --json exit=%d stderr=%q", res.code, res.stderr)
	}
	var root struct {
		OK   bool `json:"ok"`
		Data struct {
			SchemaVersion int               `json:"schema_version"`
			Name          string            `json:"name"`
			Version       string            `json:"version"`
			Commands      []map[string]any  `json:"commands"`
			GlobalFlags   []string          `json:"global_flags"`
			GlobalExits   map[string]string `json:"global_exit_codes"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &root); err != nil {
		t.Fatalf("help --json invalid: %v\n%s", err, res.stdout)
	}
	if !root.OK || root.Data.SchemaVersion != 1 || root.Data.Name != "crabbro" || root.Data.Version != version.Version {
		t.Fatalf("help root metadata = %+v", root)
	}
	if len(root.Data.GlobalFlags) == 0 || len(root.Data.GlobalExits) == 0 || len(root.Data.Commands) == 0 {
		t.Fatalf("help root missing commands/global flags/exits: %s", res.stdout)
	}
	var foundListen, foundStatus, foundList bool
	for _, cmd := range root.Data.Commands {
		path, _ := cmd["path"].([]any)
		name := ""
		for _, p := range path {
			name += p.(string) + " "
		}
		name = strings.TrimSpace(name)
		switch name {
		case "listen":
			foundListen = true
			if v, ok := cmd["streaming"].(bool); !ok || !v {
				t.Fatalf("listen streaming field = %#v", cmd["streaming"])
			}
		case "status":
			foundStatus = true
			if _, ok := cmd["deprecated"]; !ok {
				t.Fatalf("status missing deprecated field")
			}
			if _, ok := cmd["aliases"].([]any); !ok {
				t.Fatalf("status missing aliases field")
			}
			if _, ok := cmd["exit_codes"].([]any); !ok {
				t.Fatalf("status missing exit_codes field")
			}
			flags, _ := cmd["flags"].([]any)
			if len(flags) == 0 {
				t.Fatalf("status missing flags")
			}
			f := flags[0].(map[string]any)
			for _, key := range []string{"name", "type", "required", "default", "env", "sensitive", "description"} {
				if _, ok := f[key]; !ok {
					t.Fatalf("flag missing %q: %#v", key, f)
				}
			}
		case "requests list":
			foundList = true
			aliases, _ := cmd["aliases"].([]any)
			if len(aliases) == 0 || aliases[0] != "search" {
				t.Fatalf("requests list aliases = %#v", cmd["aliases"])
			}
			flags, _ := cmd["flags"].([]any)
			foundLimit := false
			for _, raw := range flags {
				f := raw.(map[string]any)
				if f["name"] == "--limit" {
					foundLimit = true
					if f["type"] != "integer" || f["default"] != float64(100) {
						t.Fatalf("--limit metadata = %#v", f)
					}
				}
			}
			if !foundLimit {
				t.Fatalf("requests list missing --limit flag")
			}
		}
	}
	if !foundListen || !foundStatus || !foundList {
		t.Fatalf("help --json missing commands: listen=%v status=%v requests list=%v", foundListen, foundStatus, foundList)
	}

	ver := runCLI(t, []string{"version", "--json"}, "", nil)
	if ver.code != 0 {
		t.Fatalf("version --json exit=%d stderr=%q", ver.code, ver.stderr)
	}
	var vdoc struct {
		OK   bool `json:"ok"`
		Data struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(ver.stdout), &vdoc); err != nil || !vdoc.OK || vdoc.Data.Name != "crabbro" || vdoc.Data.Version != version.Version {
		t.Fatalf("version --json = %v %s", err, ver.stdout)
	}
}

func TestListenNDJSONEventAndTerminalRecordTypes(t *testing.T) {
	rec := ndjsonEventRecord(api.Event{
		ID:      7,
		Type:    api.EventRequestStarted,
		Payload: map[string]any{"authorization": "Bearer abcdef123456", "note": "ok", "raw": "\x1b[31m"},
	})
	if rec["type"] != "event" || rec["ok"] != true || rec["event_type"] != string(api.EventRequestStarted) || rec["id"] != int64(7) {
		t.Fatalf("event record = %#v", rec)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	line := string(b)
	if strings.Contains(line, "abcdef123456") || strings.Contains(line, "\x1b") {
		t.Fatalf("event record leaked secret/control: %s", line)
	}
	if !strings.Contains(line, `"note":"ok"`) {
		t.Fatalf("event record dropped safe payload: %s", line)
	}
	var buf bytes.Buffer
	if err := writeNDJSONResult(&buf, map[string]any{"events": 1}); err != nil {
		t.Fatal(err)
	}
	var terminal struct {
		Type string         `json:"type"`
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(buf.Bytes(), &terminal); err != nil || terminal.Type != "result" || !terminal.OK || terminal.Data["events"] != float64(1) {
		t.Fatalf("terminal result = %v %q", err, buf.String())
	}
}
