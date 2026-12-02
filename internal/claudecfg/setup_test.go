package claudecfg

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lidessen/crabbro/internal/mitm"
)

func TestApplyPreservesExistingSettingsAndCertificates(t *testing.T) {
	home := t.TempDir()
	crabbroCA, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	existingCA, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	existingPath := filepath.Join(home, "company.pem")
	configPath := filepath.Join(home, ".claude", "settings.json")
	settings, err := json.Marshal(map[string]any{
		"model": "sonnet",
		"env": map[string]string{
			"NODE_EXTRA_CA_CERTS": existingPath,
			"https_proxy":         "http://old.example:3128",
			"OTHER":               "keep",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{
		existingPath: existingCA.CertPEM(),
		configPath:   settings,
		filepath.Join(home, ".crabbro", "certs", "rootCA.pem"): crabbroCA.CertPEM(),
	} {
		if err := writeConfig(path, data); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := apply(home, "127.0.0.1:8080"); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model string
		Env   map[string]string
	}
	if err := json.Unmarshal(config, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "sonnet" || got.Env["OTHER"] != "keep" ||
		got.Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" || got.Env["https_proxy"] != got.Env["HTTPS_PROXY"] {
		t.Fatalf("unexpected settings: %s", config)
	}
	bundle, err := os.ReadFile(got.Env["NODE_EXTRA_CA_CERTS"])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(bundle, crabbroCA.CertPEM()) != 1 || bytes.Count(bundle, existingCA.CertPEM()) != 1 {
		t.Fatal("bundle must contain both CA certificates exactly once")
	}
}
