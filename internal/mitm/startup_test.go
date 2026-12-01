package mitm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadStartupPolicy(t *testing.T) {
	dir := t.TempDir()
	policy, err := LoadStartupPolicy(dir)
	if err != nil || policy.Enabled || len(policy.Allow) != 0 || len(policy.Deny) != 0 {
		t.Fatalf("missing config must leave MITM off: %+v, %v", policy, err)
	}
	const data = "version: 1\nenabled: true\nallow: [API.ANTHROPIC.COM, '*.münich.example']\ndeny: [private.example]\n"
	if err := os.WriteFile(filepath.Join(dir, "mitm.yaml"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err = LoadStartupPolicy(dir)
	if err != nil || !policy.Enabled || !reflect.DeepEqual(policy.Allow, []string{"api.anthropic.com", "*.xn--mnich-kva.example"}) || !reflect.DeepEqual(policy.Deny, []string{"private.example"}) {
		t.Fatalf("policy was not loaded: %+v, %v", policy, err)
	}
}

func TestLoadStartupPolicyRejectsInvalidFiles(t *testing.T) {
	for name, data := range map[string]string{
		"unknown field":        "version: 1\nallowed: ['*']\n",
		"unknown version":      "version: 2\n",
		"invalid host pattern": "version: 1\nallow: ['https://api.anthropic.com']\n",
		"multiple documents":   "version: 1\n---\nversion: 1\nenabled: true\n",
		"oversize":             "# " + strings.Repeat("x", maxStartupPolicyBytes),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "mitm.yaml"), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadStartupPolicy(dir); err == nil {
				t.Fatal("invalid MITM policy was accepted")
			}
		})
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(target, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "mitm.yaml")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStartupPolicy(dir); err == nil {
		t.Fatal("symlinked MITM policy was accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStartupPolicy(dir); err == nil {
		t.Fatal("world-writable MITM policy was accepted")
	}
}
