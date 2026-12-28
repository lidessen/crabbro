package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/bunruntime"
	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
)

func requireBunForPluginProxyTest(t *testing.T) string {
	t.Helper()
	if _, ok := os.LookupEnv("CRABBRO_BUN"); ok {
		bun, err := bunruntime.Ensure(context.Background())
		if err != nil {
			t.Fatalf("CRABBRO_BUN invalid: %v", err)
		}
		return bun
	}
	candidates := []string{"/usr/local/bin/bun", "/opt/homebrew/bin/bun"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".bun", "bin", "bun"))
	}
	if p, err := exec.LookPath("bun"); err == nil {
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			t.Setenv("CRABBRO_BUN", p)
			return p
		}
	}
	t.Skip("bun is not installed")
	return ""
}

func TestPluginUsesSignsThroughProxy(t *testing.T) {
	requireBunForPluginProxyTest(t)
	var got string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Signature")
		io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	secStore := secret.New(t.TempDir())
	mgr, err := plugin.NewManager(t.TempDir(), secStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "plugins", "hmac"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Install(src, true); err != nil {
		t.Fatal(err)
	}
	if err := secStore.Set("partner", "topsecret"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddInstance("hmac", "primary", nil, map[string]string{"partner_hmac": "partner"}); err != nil {
		t.Fatal(err)
	}
	eng := rule.NewRuleEngine()
	eng.Runtime = mgr
	script := `
version: 1
id: sign-upstream
on:
  request:
    method: POST
    path: /v1/pay
request:
  pipeline:
    - id: signed
      uses: hmac.sign
      instance: primary
      with:
        algorithm: sha256
    - uses: crabbro.set-request-header
      if: pipeline.signed.outputs.ok == true
      with:
        name: X-Signature
        value: "${{ pipeline.signed.outputs.header }}"
`
	rs := rule.NewRuleStore()
	if _, err := rs.Create("sign", 10, script); err != nil {
		t.Fatal(err)
	}
	pxy := New(":0", ring.NewRequestBuffer(4), rs, eng)
	if err := pxy.Start(); err != nil {
		t.Fatal(err)
	}
	defer pxy.Stop()
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+pxy.Addr()))}}
	resp, err := client.Post(upstream.URL+"/v1/pay", "text/plain", strings.NewReader("pay"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if !strings.HasPrefix(got, "v1=") || len(got) < 8 {
		t.Fatalf("signature = %q", got)
	}
}
