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
	if err := cmdDaemon(nil, []string{"uninstall-service", "--label", "test.service", "--plist-path", path, "--no-unload"}); err != nil {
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
		"install-service", "--dry-run", "--label", "test.service",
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
