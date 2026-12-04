package claudecfg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lidessen/crabbro/internal/mitm"
)

func TestInspect(t *testing.T) {
	home := t.TempDir()
	if got := Inspect(home, "127.0.0.1:23880"); got.Configured || got.Installed || got.Detail == "" {
		t.Fatalf("unconfigured status: %+v", got)
	}
	ca, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(home, ".crabbro", "certs", "rootCA.pem")
	if err := writeConfig(rootPath, ca.CertPEM()); err != nil {
		t.Fatal(err)
	}
	if err := apply(home, "127.0.0.1:23880", ""); err != nil {
		t.Fatal(err)
	}
	got := Inspect(home, "127.0.0.1:23880")
	if !got.Configured || !got.Installed || !got.ProxyMatches || !got.CATrusted || got.Detail != "" {
		t.Fatalf("configured status: %+v", got)
	}
	got = Inspect(home, "0.0.0.0:23880")
	if !got.Configured || got.ExpectedProxyURL != "http://127.0.0.1:23880" {
		t.Fatalf("wildcard status: %+v", got)
	}
	got = Inspect(home, "127.0.0.1:23881")
	if got.ProxyMatches || got.Configured || !got.Installed || !got.CATrusted {
		t.Fatalf("stale proxy status: %+v", got)
	}
	other, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(got.CABundlePath, other.CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	got = Inspect(home, "127.0.0.1:23880")
	if got.CATrusted || got.Configured || !got.ProxyMatches || got.Detail == "" {
		t.Fatalf("missing CA status: %+v", got)
	}
}

func TestInspectPartialArtifacts(t *testing.T) {
	for _, settings := range []string{
		`{"model":"crabbro-worker","env":false}`,
		`{"modelPicker":{"options":[{"model":"crabbro-worker"}]}}`,
		`{"env":{"NODE_EXTRA_CA_CERTS":"~/.crabbro/claude-offload-ca.pem","HTTPS_PROXY":42}}`,
		`{"env":{"HTTPS_PROXY":"http://127.0.0.1:8080"}}`,
	} {
		home := t.TempDir()
		if err := writeConfig(filepath.Join(home, ".claude", "settings.json"), []byte(settings)); err != nil {
			t.Fatal(err)
		}
		if got := Inspect(home, "127.0.0.1:8080"); !got.Installed || got.Configured {
			t.Fatalf("%s: %+v", settings, got)
		}
	}
}
