package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/provider"
)

func captureConfigLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	old := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func writeConfigFile(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestContextWindowFallbackWarningOnLoadAndReload(t *testing.T) {
	t.Run("warns for unregistered model on enabled plan", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, filepath.Join(dir, "plans"), "active.yaml", `version: 1
id: active
provider: zcode
credential: zcode_key
models: [future-model-2099]
`)
		logs := captureConfigLog(t)
		st := Open(dir)
		snap := st.Snapshot()
		if snap.Plans["active"] == nil || snap.Plans["active"].Models["future-model-2099"].ContextWindow != provider.DefaultModelContextWindow {
			t.Fatalf("expected fallback contextWindow: %+v", snap.Plans)
		}
		out := logs.String()
		if !strings.Contains(out, "gateway config warning:") || !strings.Contains(out, "future-model-2099") ||
			!strings.Contains(out, "models.yaml") || !strings.Contains(out, "200000") {
			t.Fatalf("missing fallback warning in logs: %q", out)
		}
		if len(snap.Diagnostics) != 0 {
			t.Fatalf("warning must not become a blocking diagnostic: %+v", snap.Diagnostics)
		}
	})

	t.Run("reload warns after registered model loses catalog entry", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, filepath.Join(dir, "plans"), "active.yaml", `version: 1
id: active
provider: zcode
credential: zcode_key
models: [glm-5.4]
`)
		catPath := filepath.Join(dir, ModelsCatalogFile)
		writeConfigFile(t, dir, ModelsCatalogFile, `version: 1
providers:
  zcode:
    glm-5.4:
      contextWindow: 1000000
`)
		logs := captureConfigLog(t)
		st := Open(dir)
		snap := st.Snapshot()
		if got := snap.Plans["active"].Models["glm-5.4"].ContextWindow; got != 1000000 {
			t.Fatalf("registered model contextWindow = %d, want 1000000", got)
		}
		if strings.Contains(logs.String(), "gateway config warning:") {
			t.Fatalf("registered model must not warn: %q", logs.String())
		}

		logs.Reset()
		if err := os.Remove(catPath); err != nil {
			t.Fatal(err)
		}
		diags, complete := st.Reload()
		if !complete || len(diags) != 0 {
			t.Fatalf("reload with fallback model failed: complete=%v diags=%+v", complete, diags)
		}
		snap = st.Snapshot()
		if len(snap.Diagnostics) != 0 {
			t.Fatalf("reload produced blocking diagnostics: %+v", snap.Diagnostics)
		}
		if got := snap.Plans["active"].Models["glm-5.4"].ContextWindow; got != provider.DefaultModelContextWindow {
			t.Fatalf("fallback contextWindow = %d, want %d", got, provider.DefaultModelContextWindow)
		}
		out := logs.String()
		if !strings.Contains(out, "gateway config warning:") || !strings.Contains(out, "glm-5.4") {
			t.Fatalf("missing reload fallback warning: %q", out)
		}
	})

	t.Run("only unregistered active plan model warns", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, filepath.Join(dir, "plans"), "disabled.yaml", `version: 1
id: disabled
enabled: false
provider: zcode
credential: zcode_key
models: [disabled-model]
`)
		writeConfigFile(t, filepath.Join(dir, "plans"), "explicit.yaml", `version: 1
id: explicit
provider: zcode
credential: zcode_key
models:
  explicit-model:
    contextWindow: 500000
`)
		writeConfigFile(t, filepath.Join(dir, "plans"), "mixed.yaml", `version: 1
id: mixed
provider: zcode
credential: zcode_key
models: [registered-model, unregistered-model]
`)
		writeConfigFile(t, dir, ModelsCatalogFile, `version: 1
providers:
  zcode:
    registered-model:
      contextWindow: 777000
`)
		logs := captureConfigLog(t)
		st := Open(dir)
		if snap := st.Snapshot(); snap.Plans["mixed"].Models["registered-model"].ContextWindow != 777000 ||
			snap.Plans["explicit"].Models["explicit-model"].ContextWindow != 500000 ||
			snap.Plans["mixed"].Models["unregistered-model"].ContextWindow != provider.DefaultModelContextWindow {
			t.Fatalf("unexpected materialized context windows")
		}
		out := logs.String()
		if strings.Contains(out, `model "disabled-model"`) {
			t.Fatalf("disabled plan must not warn: %q", out)
		}
		if strings.Contains(out, `model "explicit-model"`) {
			t.Fatalf("explicit contextWindow must not warn: %q", out)
		}
		if strings.Contains(out, `model "registered-model"`) {
			t.Fatalf("registered model must not warn: %q", out)
		}
		if !strings.Contains(out, `model "unregistered-model"`) {
			t.Fatalf("unregistered active model must warn: %q", out)
		}
		if got := strings.Count(out, "gateway config warning:"); got != 1 {
			t.Fatalf("warning count = %d, want 1: %q", got, out)
		}
	})

	t.Run("canonical family default suppresses warning when contextWindow set and warns when omitted", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "plans"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, filepath.Join(dir, "plans"), "active.yaml", `version: 1
id: active
provider: zcode
credential: zcode_key
models: [deepseek/deepseek-v4.1-flash, vendor/no-ctx-model]
`)
		writeConfigFile(t, dir, ModelsCatalogFile, `version: 1
defaults:
  deepseek-v4.1-flash:
    contextWindow: 128000
  no-ctx-model:
    codingScore: 0.8
providers:
  zcode:
    deepseek/deepseek-v4.1-flash:
      codingScore: 0.9
`)
		logs := captureConfigLog(t)
		st := Open(dir)
		snap := st.Snapshot()
		ds := snap.Plans["active"].Models["deepseek/deepseek-v4.1-flash"]
		if ds.ContextWindow != 128000 || !ds.HasKnownContextWindow() || ds.EffectiveCodingScore() != 0.9 {
			t.Fatalf("unexpected canonical-matched model: %+v", ds)
		}
		noCtx := snap.Plans["active"].Models["vendor/no-ctx-model"]
		if noCtx.ContextWindow != provider.DefaultModelContextWindow || noCtx.HasKnownContextWindow() {
			t.Fatalf("no-ctx-model should fall back as unknown: %+v", noCtx)
		}
		out := logs.String()
		if strings.Contains(out, `model "deepseek/deepseek-v4.1-flash"`) {
			t.Fatalf("canonical-matched model with contextWindow must not warn: %q", out)
		}
		if !strings.Contains(out, `model "vendor/no-ctx-model"`) || !strings.Contains(out, "has no contextWindow metadata in models.yaml") {
			t.Fatalf("canonical-matched model without contextWindow must emit non-blocking warning: %q", out)
		}
		if len(snap.Diagnostics) != 0 {
			t.Fatalf("warnings must not become blocking diagnostics: %+v", snap.Diagnostics)
		}
	})
}
