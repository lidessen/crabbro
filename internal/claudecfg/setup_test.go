package claudecfg

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lidessen/crabbro/internal/mitm"
)

func TestApplySetsBothHTTPSProxyCases(t *testing.T) {
	home := t.TempDir()
	ca, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(home, ".claude", "settings.json")
	if err := writeConfig(configPath, []byte(`{"env":{}}`)); err != nil {
		t.Fatal(err)
	}
	if err := writeConfig(filepath.Join(home, ".crabbro", "certs", "rootCA.pem"), ca.CertPEM()); err != nil {
		t.Fatal(err)
	}
	if err := apply(home, "127.0.0.1:8080", ""); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Env map[string]string
	}
	if err := json.Unmarshal(config, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy"} {
		if got.Env[key] != "http://127.0.0.1:8080" {
			t.Errorf("%s = %q, want http://127.0.0.1:8080", key, got.Env[key])
		}
	}
}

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
		"modelPicker": map[string]any{
			"replace": true,
			"options": []map[string]string{{"model": "custom", "label": "Custom"}},
		},
		"env": map[string]string{
			"NODE_EXTRA_CA_CERTS":          existingPath,
			"https_proxy":                  "http://old.example:3128",
			"CLAUDE_CODE_AUTO_MODE_SERVER": "1",
			"CLAUDE_CODE_AUTO_MODE_MODEL":  "claude-haiku-5-5",
			"OTHER":                        "keep",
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
		if err := apply(home, "127.0.0.1:8080", "test-advisor"); err != nil {
			t.Fatal(err)
		}
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		AdvisorModel string
		Model        string
		Env          map[string]string
		ModelPicker  struct {
			Replace bool
			Options []map[string]string
		}
	}
	if err := json.Unmarshal(config, &got); err != nil {
		t.Fatal(err)
	}
	if got.Env["CLAUDE_CODE_AUTO_MODE_SERVER"] != "0" || got.Env["CLAUDE_CODE_AUTO_MODE_MODEL"] != "claude-haiku-5-5" {
		t.Fatal("setup must request separate classifier calls and preserve the classifier model")
	}
	if got.AdvisorModel != "test-advisor" || got.Env["CLAUDE_CODE_ENABLE_EXPERIMENTAL_ADVISOR_TOOL"] != "1" {
		t.Fatal("missing gateway advisor")
	}
	if got.Model != "crabbro-worker" || got.Env["OTHER"] != "keep" ||
		got.Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" || got.Env["https_proxy"] != got.Env["HTTPS_PROXY"] {
		t.Fatalf("unexpected settings: %s", config)
	}
	options := got.ModelPicker.Options
	if !got.ModelPicker.Replace || len(options) != 2 ||
		options[0]["model"] != "custom" || options[0]["label"] != "Custom" ||
		options[1]["model"] != "crabbro-worker" || options[1]["label"] != "Crabbro Worker" ||
		options[1]["behavesAs"] != "sonnet" {
		t.Fatalf("unexpected model picker: %#v", got.ModelPicker)
	}
	bundle, err := os.ReadFile(got.Env["NODE_EXTRA_CA_CERTS"])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(bundle, crabbroCA.CertPEM()) != 1 || bytes.Count(bundle, existingCA.CertPEM()) != 1 {
		t.Fatal("bundle must contain both CA certificates exactly once")
	}
}
