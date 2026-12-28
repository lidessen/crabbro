package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

const offloadTestScript = `version: 1
id: test
on:
  request:
    method: POST
    host: api.anthropic.com
    path: /v1/messages
request:
  pipeline:
    - select:
        cases:
          - if: 'true'
            pipeline:
              - uses: crabbro.gateway-offload
                with:
                  protocol: anthropic-messages
                  modelOverrides:
                    - models: [claude]
                      target: route
`

type offloadFixture struct {
	status  shared.StatusResponse
	mitm    shared.MITMStatusResponse
	rules   []*shared.Rule
	routes  []shared.GatewayRouteStatus
	plans   []shared.GatewayPlanStatus
	toggles map[string]bool
}

func newOffloadServer(t *testing.T, f *offloadFixture) *clientConfig {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cb-off-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "socket"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, f.status) })
	mux.HandleFunc("/v1/mitm/status", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, f.mitm) })
	mux.HandleFunc("/v1/rules", func(w http.ResponseWriter, r *http.Request) { writeStatus(w, shared.ListRulesResponse{Rules: f.rules}) })
	mux.HandleFunc("/v1/gateway/routes", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, shared.GatewayRouteListResponse{Routes: f.routes})
	})
	mux.HandleFunc("/v1/gateway/plans", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, shared.GatewayPlanListResponse{Plans: f.plans})
	})
	mux.HandleFunc("/v1/rules/", func(w http.ResponseWriter, r *http.Request) {
		var req shared.ToggleRuleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		f.toggles[r.URL.Path] = req.Enabled
		writeStatus(w, req)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return &clientConfig{UDS: ln.Addr().String(), UDSExplicit: true}
}
func readyFixture() *offloadFixture {
	return &offloadFixture{status: shared.StatusResponse{GatewayEnabled: true, MITMEnabled: true, ProxyAddr: "127.0.0.1:23880", GatewayAddr: "127.0.0.1:23881"}, mitm: shared.MITMStatusResponse{AllowPatterns: []string{"api.anthropic.com"}}, rules: []*shared.Rule{{ID: "one", Name: "test", Enabled: true, Script: offloadTestScript}}, routes: []shared.GatewayRouteStatus{{ID: "route", Enabled: true}}, toggles: map[string]bool{}}
}
func configuredHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(home, ".crabbro", "certs")
	claudeDir := filepath.Join(home, ".claude")
	for _, dir := range []string{certDir, claudeDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ca := filepath.Join(certDir, "rootCA.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"env": map[string]string{"HTTPS_PROXY": "http://127.0.0.1:23880", "NODE_EXTRA_CA_CERTS": ca}})
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	return home
}
func TestOffloadStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*offloadFixture)
		badHome bool
		step    string
	}{
		{name: "ready"}, {name: "mitm", mutate: func(f *offloadFixture) { f.status.MITMEnabled = false }, step: "crabbro mitm enable"}, {name: "host", mutate: func(f *offloadFixture) { f.mitm.AllowPatterns = nil }, step: "crabbro mitm allow add api.anthropic.com"}, {name: "disabled", mutate: func(f *offloadFixture) { f.rules[0].Enabled = false }, step: "crabbro gateway offload enable one"}, {name: "claude", badHome: true, step: "crabbro gateway offload setup-claude"}, {name: "empty", mutate: func(f *offloadFixture) { f.rules = nil }, step: offloadCreate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := readyFixture()
			if tc.mutate != nil {
				tc.mutate(f)
			}
			cfg := newOffloadServer(t, f)
			home := configuredHome(t)
			if tc.badHome {
				home = t.TempDir()
			}
			got, err := buildGatewayOffloadStatus(cfg, home)
			if err != nil {
				t.Fatal(err)
			}
			if tc.step == "" {
				if !got.Ready || len(got.Issues) != 0 || len(got.NextSteps) != 0 {
					t.Fatalf("not ready: %+v", got)
				}
			} else if got.Ready || !strings.Contains(strings.Join(got.NextSteps, "\n"), tc.step) {
				t.Fatalf("unexpected status: %+v", got)
			}
		})
	}
}
func TestOffloadCommands(t *testing.T) {
	f := readyFixture()
	cfg := newOffloadServer(t, f)
	for _, tc := range []struct {
		args    []string
		path    string
		enabled bool
	}{{[]string{"enable", "explicit"}, "/v1/rules/explicit/toggle", true}, {[]string{"disable", "explicit"}, "/v1/rules/explicit/toggle", false}, {[]string{"enable"}, "/v1/rules/one/toggle", true}, {[]string{"disable"}, "/v1/rules/one/toggle", false}} {
		captureStdout(func() {
			if err := gatewayOffload(cfg, tc.args); err != nil {
				t.Error(err)
			}
		})
		if got, ok := f.toggles[tc.path]; !ok || got != tc.enabled {
			t.Errorf("toggle %s = %v, present %v", tc.path, got, ok)
		}
	}
	f.rules = append(f.rules, &shared.Rule{ID: "two", Script: offloadTestScript})
	if err := gatewayOffload(cfg, []string{"enable"}); err == nil || !strings.Contains(err.Error(), "one, two") {
		t.Fatalf("multiple rules: %v", err)
	}
	t.Setenv("HOME", configuredHome(t))
	out := captureStdout(func() {
		if err := gatewayOffload(cfg, []string{"status", "--pretty"}); err != nil {
			t.Error(err)
		}
	})
	for _, want := range []string{"[ok] Gateway:", "[ok] MITM:", "[ok] Offload rules:", "[ok] Claude Code:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestOffloadParseNestedStages(t *testing.T) {
	got, ok := parseOffload(&shared.Rule{ID: "one", Enabled: true, Script: offloadTestScript})
	if !ok || got.Host != "api.anthropic.com" || got.Match != "POST api.anthropic.com /v1/messages" || !got.UsesClaude || len(got.Targets) != 1 || got.Targets[0] != "route" {
		t.Fatalf("unexpected parsed rule: %+v, found=%t", got, ok)
	}
}

func TestOffloadStatusWildcardProfilesFrameAndPlanManagedToggle(t *testing.T) {
	f := readyFixture()
	f.routes = []shared.GatewayRouteStatus{{ID: "wild", Enabled: true, Models: []string{"claude-*"}}}
	f.plans = []shared.GatewayPlanStatus{{ID: "restricted", Enabled: true, DirectEnabled: true, DirectProfiles: []string{"work"}, Models: []string{"m1"}}}
	f.rules = []*shared.Rule{
		{
			ID:      "frame-ws",
			Name:    "Frame WS",
			Enabled: true,
			Script: `version: 1
id: frame-ws
on:
  request:
    host: api.anthropic.com
    path: /v1/realtime
frame:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: responses
        model: claude-sonnet
        modelMap:
          'x': restricted/m1
`,
		},
	}
	cfg := newOffloadServer(t, f)
	got, err := buildGatewayOffloadStatus(cfg, configuredHome(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != 1 || got.Rules[0].TargetsResolved {
		t.Fatalf("expected profile-restricted direct target in modelMap to fail resolution: %+v", got.Rules)
	}

	// Remove profile restriction: wildcard route + direct plan both resolve.
	f.plans[0].DirectProfiles = nil
	got, err = buildGatewayOffloadStatus(cfg, configuredHome(t))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Ready || !got.Rules[0].TargetsResolved {
		t.Fatalf("expected wildcard route + unrestricted direct plan to resolve: %+v", got)
	}

	// Managed gateway-plan rule refuses CLI toggle.
	f.rules[0].Source = "gateway-plan"
	if err := gatewayOffload(cfg, []string{"disable", "frame-ws"}); err == nil || !strings.Contains(err.Error(), "managed by a gateway plan") {
		t.Fatalf("expected managed rule toggle rejection, got %v", err)
	}
}
