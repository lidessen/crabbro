package main

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestRenderServicePlist(t *testing.T) {
	data, err := renderServicePlist("test&label", "/tmp/a<b", "/tmp/out", "/tmp/err")
	if err != nil {
		t.Fatal(err)
	}
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		_, err := decoder.Token()
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}
	}
	for _, want := range []string{"test&amp;label", "/tmp/a&lt;b", "ProgramArguments", "RunAtLoad", "KeepAlive", "StandardOutPath", "StandardErrorPath"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestDaemonServiceCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "agents", "test.plist")
	bin := filepath.Join(home, "crabbrod")
	args := []string{"--label", "test.service", "--plist-path", path, "--bin", bin}
	if err := cmdDaemon(nil, append([]string{"install-service", "--dry-run"}, args...)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote plist: %v", err)
	}
	if err := cmdDaemon(nil, append([]string{"install-service", "--no-load", "--json"}, args...)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		mock := filepath.Join(home, "launchctl")
		if err := os.WriteFile(mock, []byte("#!/bin/sh\nexit 113\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", home)
	}
	if err := cmdDaemon(nil, []string{"service-status", "--label", "test.service", "--plist-path", path, "--json"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdDaemon(nil, []string{"uninstall-service", "--label", "test.service", "--plist-path", path, "--no-unload", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plist remains: %v", err)
	}
}

func TestDaemonServiceLogPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	old := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = old }()
	err = cmdDaemon(nil, []string{
		"install-service", "--dry-run", "--json", "--label", "test.service",
		"--plist-path", filepath.Join(home, "agents", "test.plist"),
		"--bin", filepath.Join(home, "crabbrod"),
	})
	os.Stdout = old
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Plist string `json:"plist"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	logDir := shared.LaunchAgentLogDir(home)
	for _, want := range []string{
		"<key>StandardOutPath</key><string>" + filepath.Join(logDir, "crabbrod.log") + "</string>",
		"<key>StandardErrorPath</key><string>" + filepath.Join(logDir, "crabbrod.err.log") + "</string>",
	} {
		if !strings.Contains(result.Plist, want) {
			t.Errorf("plist missing %q:\n%s", want, result.Plist)
		}
	}
}

func TestDaemonServiceOutputDefaultsToJSONAndPrettyOptsIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "agents", "test.plist")
	args := []string{"install-service", "--dry-run", "--label", "test.service", "--plist-path", path, "--bin", filepath.Join(home, "crabbrod")}

	asJSON := captureStdout(func() {
		if err := cmdDaemon(nil, args); err != nil {
			t.Fatal(err)
		}
	})
	var decoded map[string]any
	if err := json.Unmarshal([]byte(asJSON), &decoded); err != nil {
		t.Fatalf("default output is not JSON: %v\n%s", err, asJSON)
	}
	if decoded["label"] != "test.service" || decoded["plistPath"] != path || decoded["dryRun"] != true {
		t.Fatalf("default JSON decoded = %#v", decoded)
	}

	human := captureStdout(func() {
		if err := cmdDaemon(nil, append(args, "--pretty")); err != nil {
			t.Fatal(err)
		}
	})
	if json.Valid([]byte(human)) {
		t.Fatalf("--pretty output unexpectedly valid JSON: %q", human)
	}
	if !strings.Contains(human, "label=test.service\n") || !strings.Contains(human, "plistPath="+path+"\n") {
		t.Fatalf("--pretty output missing fields: %q", human)
	}
}

func TestDaemonServiceFailureReturnsErrorWithoutWritingStdout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	args := []string{"install-service", "--dry-run", "--label", "bad/label"}
	for name, runArgs := range map[string][]string{
		"default":  args,
		"--pretty": append(append([]string(nil), args...), "--pretty"),
	} {
		t.Run(name, func(t *testing.T) {
			out := captureStdout(func() {
				if err := cmdDaemon(nil, runArgs); err == nil || !strings.Contains(err.Error(), "invalid service label") {
					t.Fatalf("error = %v, want invalid service label", err)
				}
			})
			if strings.TrimSpace(out) != "" {
				t.Fatalf("command wrote stdout on failure: %q", out)
			}
		})
	}
}

func TestDaemonServicePlistWriteIsAtomic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.plist")
	if err := os.WriteFile(path, []byte("old-plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"install-service", "--no-load", "--label", "test.service",
		"--plist-path", path, "--bin", filepath.Join(home, "crabbrod"),
	}
	if err := cmdDaemon(nil, args); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "old-plist" || !strings.Contains(string(data), "test.service") {
		t.Fatalf("plist was not replaced: %q", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("plist mode = %o, want 0600", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}

	// A failed atomic write must preserve the previous plist and leave no temp file.
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err = cmdDaemon(nil, []string{
		"install-service", "--no-load", "--label", "test.service",
		"--plist-path", path, "--bin", filepath.Join(home, "other-crabbrod"),
	})
	if err == nil {
		t.Fatal("expected write failure in read-only directory")
	}
	_ = os.Chmod(dir, 0o700)
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(before) {
		t.Fatalf("failed write changed existing plist: before=%q after=%q", before, after)
	}
}
