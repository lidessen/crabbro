package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func testLog(t *testing.T, limit int64) *rotatingLog {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "crabbrod.log"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return &rotatingLog{file: f, limit: limit, backups: 3}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// openLogStderr mimics an inherited stderr fd opened by a launcher.
func openLogStderr(t *testing.T, path string, perm os.FileMode) *os.File {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestLogRetention(t *testing.T) {
	w := testLog(t, 4)
	if _, err := w.file.WriteString("old-0000"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"11", "11", "2222", "3333", "4444"} {
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	for suffix, want := range map[string]string{"": "4444", ".1": "3333", ".2": "2222", ".3": "1111"} {
		got, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", suffix, got, err)
		}
	}
	if _, err := os.Stat(w.file.Name() + ".4"); !os.IsNotExist(err) {
		t.Fatal("unexpected extra backup")
	}
}

func TestConcurrentLogRotation(t *testing.T) {
	w := testLog(t, 100)
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			if _, err := fmt.Fprintf(w, "%03d\n", i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var all string
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		b, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || len(b) != 100 {
			t.Fatalf("%s: %d %v", suffix, len(b), err)
		}
		all += string(b)
	}
	for i := range 100 {
		if strings.Count(all, fmt.Sprintf("%03d\n", i)) != 1 {
			t.Errorf("missing or repeated %d", i)
		}
	}
}

func TestDaemonLogRedirect(t *testing.T) {
	w := testLog(t, 4)
	restore := setupDaemonLog(filepath.Dir(w.file.Name()), w.file)
	defer restore()
	active, ok := log.Writer().(*rotatingLog)
	if !ok {
		t.Fatal("redirected stderr did not enable rotation")
	}
	active.limit = 4
	if _, err := active.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.file.WriteString("!"); err != nil {
		t.Fatal(err)
	}
	for suffix, want := range map[string]string{"": "5678!", ".1": "1234"} {
		got, err := os.ReadFile(w.file.Name() + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", suffix, got, err)
		}
	}
}

func TestSetupDaemonLogManagedPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		log  func(udsDir, home string) string
	}{
		{"daemon start log", func(udsDir, _ string) string { return filepath.Join(udsDir, "crabbrod.log") }},
		{"launchagent stderr", func(_, home string) string { return filepath.Join(shared.LaunchAgentLogDir(home), "crabbrod.err.log") }},
		{"launchagent stdout", func(_, home string) string { return filepath.Join(shared.LaunchAgentLogDir(home), "crabbrod.log") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			udsDir, home := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			path := tc.log(udsDir, home)
			stderr := openLogStderr(t, path, 0600)
			restore := setupDaemonLog(udsDir, stderr)
			defer restore()
			active, ok := log.Writer().(*rotatingLog)
			if !ok {
				t.Fatal("managed daemon log did not enable rotation")
			}
			active.limit = 4
			if _, err := active.Write([]byte("12345678")); err != nil {
				t.Fatal(err)
			}
			if _, err := stderr.WriteString("!"); err != nil {
				t.Fatal(err)
			}
			for suffix, want := range map[string]string{"": "5678!", ".1": "1234"} {
				got, err := os.ReadFile(path + suffix)
				if err != nil || string(got) != want {
					t.Fatalf("%s: %q %v", suffix, got, err)
				}
			}
		})
	}
}

func TestSetupDaemonLogLeavesUnmanagedStderrAlone(t *testing.T) {
	captureLog(t)
	udsDir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if restore := setupDaemonLog(udsDir, w); restore == nil {
		t.Fatal("nil restore func")
	} else {
		restore()
	}
	if _, ok := log.Writer().(*rotatingLog); ok {
		t.Fatal("foreground pipe stderr enabled rotation")
	}

	custom := openLogStderr(t, filepath.Join(udsDir, "custom.log"), 0600)
	restore := setupDaemonLog(udsDir, custom)
	defer restore()
	if _, ok := log.Writer().(*rotatingLog); ok {
		t.Fatal("custom redirect enabled rotation")
	}
}

func TestSetupDaemonLogFallbackOnOpenError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permission checks")
	}
	udsDir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(shared.LaunchAgentLogDir(home), "crabbrod.err.log")
	// Write-only file: openable as inherited stderr, but not O_RDWR for rotation.
	stderr := openLogStderr(t, path, 0200)
	buf := captureLog(t)
	restore := setupDaemonLog(udsDir, stderr)
	defer restore()
	if _, ok := log.Writer().(*rotatingLog); ok {
		t.Fatal("rotation enabled despite open failure")
	}
	if !strings.Contains(buf.String(), "daemon log rotation disabled") || !strings.Contains(buf.String(), path) {
		t.Fatalf("expected warning with path, got %q", buf.String())
	}
	log.Printf("still logging")
	if !strings.Contains(buf.String(), "still logging") {
		t.Fatal("inherited stderr fallback lost log output")
	}
}

func TestSetupDaemonLogTightensExistingPermissions(t *testing.T) {
	udsDir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(shared.LaunchAgentLogDir(home), "crabbrod.err.log")
	stderr := openLogStderr(t, path, 0644)
	if err := stderr.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	restore := setupDaemonLog(udsDir, stderr)
	defer restore()
	active, ok := log.Writer().(*rotatingLog)
	if !ok {
		t.Fatal("managed daemon log did not enable rotation")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("existing log permissions = %04o, want 0600", got)
	}
	active.limit = 4
	if _, err := active.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("rotated backup permissions = %04o, want 0600", got)
	}
}
