package claudecfg

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

func TestInstallUpdateUninstall(t *testing.T) {
	home := t.TempDir()
	ca, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if err := writeConfig(path, []byte(`{"env":{"OTHER":"keep"},"modelPicker":{"replace":true,"options":[{"model":"custom"}]},"other":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := writeConfig(filepath.Join(home, ".crabbro", "certs", "rootCA.pem"), ca.CertPEM()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := apply(home, "127.0.0.1:8080", ""); err != nil {
			t.Fatal(err)
		}
		if got := Inspect(home, "127.0.0.1:8080"); !got.Configured || !got.Installed {
			t.Fatalf("status: %+v", got)
		}
	}
	for range 2 {
		if err := uninstall(home, ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := Inspect(home, "127.0.0.1:8080"); got.Installed || got.Configured {
		t.Fatalf("status after uninstall: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".crabbro", "claude-offload-ca.pem")); !os.IsNotExist(err) {
		t.Fatalf("bundle still exists: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	env := got["env"].(map[string]any)
	picker := got["modelPicker"].(map[string]any)
	options := picker["options"].([]any)
	if len(env) != 1 || env["OTHER"] != "keep" || got["model"] != nil || got["other"] != true || picker["replace"] != true || len(options) != 1 || options[0].(map[string]any)["model"] != "custom" {
		t.Fatalf("unexpected settings: %s", data)
	}
}

func TestUninstallPreservesUnrelatedProxy(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	input := `{"env":{"HTTPS_PROXY":"http://company.example:3128","NODE_EXTRA_CA_CERTS":"/company.pem","CLAUDE_CODE_AUTO_MODE_SERVER":"0"}}`
	if err := writeConfig(path, []byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := uninstall(home, "127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(input), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settings changed: %s", data)
	}
}

func TestUninstallKnownProxyAndEmptyObjects(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	input := `{"env":{"HTTPS_PROXY":"http://127.0.0.1:8080","https_proxy":"http://127.0.0.1:8080","CLAUDE_CODE_AUTO_MODE_SERVER":"0"},"model":"crabbro-worker","modelPicker":{"options":[{"model":"crabbro-worker"}]}}`
	if err := writeConfig(path, []byte(input)); err != nil {
		t.Fatal(err)
	}
	if err := uninstall(home, "127.0.0.1:8080"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("managed settings remain: %s", data)
	}
}

func TestUninstallWithoutDaemonOrSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Uninstall(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}
