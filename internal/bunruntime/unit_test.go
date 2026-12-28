package bunruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPinnedChecksumsAreCompleteAndValid(t *testing.T) {
	expected := []string{
		"bun-darwin-aarch64.zip",
		"bun-darwin-x64.zip",
		"bun-darwin-x64-baseline.zip",
		"bun-linux-aarch64.zip",
		"bun-linux-aarch64-musl.zip",
		"bun-linux-x64-baseline.zip",
		"bun-linux-x64.zip",
		"bun-linux-x64-musl-baseline.zip",
		"bun-linux-x64-musl.zip",
		"bun-windows-x64-baseline.zip",
		"bun-windows-x64.zip",
		"bun-windows-aarch64.zip",
	}
	if len(pinnedChecksums) != len(expected) {
		t.Fatalf("pinned checksum table has %d entries, want %d", len(pinnedChecksums), len(expected))
	}
	for _, archive := range expected {
		digest, ok := pinnedChecksums[archive]
		if !ok {
			t.Fatalf("missing pinned checksum for %s", archive)
		}
		if !validSHA256(digest) {
			t.Fatalf("invalid pinned checksum for %s: %q", archive, digest)
		}
	}
}

func TestSelectPlatformTarget(t *testing.T) {
	tests := []struct {
		goos    string
		goarch  string
		musl    bool
		archive string
		target  string
		binary  string
	}{
		{"darwin", "arm64", false, "bun-darwin-aarch64.zip", "darwin-aarch64", "bun"},
		{"darwin", "amd64", false, "bun-darwin-x64.zip", "darwin-x64", "bun"},
		{"linux", "arm64", false, "bun-linux-aarch64.zip", "linux-aarch64", "bun"},
		{"linux", "arm64", true, "bun-linux-aarch64-musl.zip", "linux-aarch64-musl", "bun"},
		{"linux", "amd64", false, "bun-linux-x64-baseline.zip", "linux-x64-baseline", "bun"},
		{"linux", "amd64", true, "bun-linux-x64-musl-baseline.zip", "linux-x64-musl-baseline", "bun"},
		{"windows", "amd64", false, "bun-windows-x64-baseline.zip", "windows-x64-baseline", "bun.exe"},
		{"windows", "arm64", false, "bun-windows-aarch64.zip", "windows-aarch64", "bun.exe"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%s/musl=%t", tt.goos, tt.goarch, tt.musl), func(t *testing.T) {
			got, err := selectPlatformTarget(tt.goos, tt.goarch, tt.musl)
			if err != nil {
				t.Fatalf("selectPlatformTarget: %v", err)
			}
			if got.Archive != tt.archive || got.Target != tt.target || got.BinaryName != tt.binary {
				t.Fatalf("selectPlatformTarget = %+v, want archive=%s target=%s binary=%s", got, tt.archive, tt.target, tt.binary)
			}
			if _, ok := pinnedChecksums[got.Archive]; !ok {
				t.Fatalf("selected archive %s has no pinned checksum", got.Archive)
			}
		})
	}
	if _, err := selectPlatformTarget("plan9", "amd64", false); err == nil {
		t.Fatal("unsupported platform must fail")
	}
}

func TestIsMuslInterpreter(t *testing.T) {
	if !isMuslInterpreter("/lib/ld-musl-x86_64.so.1") {
		t.Fatal("musl loader must be detected")
	}
	if !isMuslInterpreter("/lib/ld-musl-aarch64.so.1") {
		t.Fatal("musl aarch64 loader must be detected")
	}
	if isMuslInterpreter("/lib64/ld-linux-x86-64.so.2") {
		t.Fatal("glibc loader must not be treated as musl")
	}
}

func TestResolveChecksum(t *testing.T) {
	archive := "bun-darwin-aarch64.zip"
	pinned := pinnedChecksums[archive]
	got, err := resolveChecksum(PinnedVersion, archive, "")
	if err != nil || got != pinned {
		t.Fatalf("pinned checksum = %q, %v; want %q", got, err, pinned)
	}
	got, err = resolveChecksum(PinnedVersion, archive, strings.ToUpper(pinned))
	if err != nil || got != pinned {
		t.Fatalf("matching uppercase checksum rejected: %q, %v", got, err)
	}
	if _, err := resolveChecksum(PinnedVersion, archive, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "embedded checksum") {
		t.Fatalf("pinned checksum override must be rejected, got %v", err)
	}
	custom := strings.Repeat("a", 64)
	got, err = resolveChecksum("1.5.0-test", "custom.zip", strings.ToUpper(custom))
	if err != nil || got != custom {
		t.Fatalf("custom checksum = %q, %v; want %q", got, err, custom)
	}
	if _, err := resolveChecksum("1.5.0-test", "custom.zip", ""); err == nil {
		t.Fatal("non-pinned version without SHA-256 must fail")
	}
	if _, err := resolveChecksum("1.5.0-test", "custom.zip", "short"); err == nil {
		t.Fatal("malformed SHA-256 must fail")
	}
}

func TestValidateVersion(t *testing.T) {
	for _, version := range []string{"1.5.0", "1.5.0-local", "1.5.0+build.1", "2.0.0-canary.1"} {
		if err := validateVersion(version); err != nil {
			t.Errorf("validateVersion(%q) = %v, want nil", version, err)
		}
	}
	for _, version := range []string{"", "../1.5.0", "1.5/0", `1.5\0`, ".hidden", "-bad", "1.5 0", strings.Repeat("1", 65)} {
		if err := validateVersion(version); err == nil {
			t.Errorf("validateVersion(%q) = nil, want error", version)
		}
	}
}

func TestWindowsExecutableExtensionValidation(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"bun.exe", "bun.EXE", "bun.cmd", "bun.bat", "bun.com"} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("binary"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := validateExecutablePathFor("windows", file, "CRABBRO_BUN", ""); err != nil {
			t.Errorf("validateExecutablePathFor windows accepted extension %s with error: %v", name, err)
		}
	}
	txt := filepath.Join(dir, "bun.txt")
	if err := os.WriteFile(txt, []byte("text"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateExecutablePathFor("windows", txt, "CRABBRO_BUN", ".COM;.EXE;.BAT;.CMD"); err == nil ||
		!strings.Contains(err.Error(), "not executable") {
		t.Fatalf("validateExecutablePathFor windows accepted bun.txt: %v", err)
	}
	ps1 := filepath.Join(dir, "bun.ps1")
	if err := os.WriteFile(ps1, []byte("script"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateExecutablePathFor("windows", ps1, "CRABBRO_BUN", ""); err == nil {
		t.Fatal("validateExecutablePathFor windows accepted .ps1 without PATHEXT")
	}
	if err := validateExecutablePathFor("windows", ps1, "CRABBRO_BUN", ".COM;.EXE;.PS1"); err != nil {
		t.Fatalf("validateExecutablePathFor windows rejected PATHEXT extension: %v", err)
	}
	if err := validateExecutablePathFor("windows", filepath.Join(dir, "missing.exe"), "CRABBRO_BUN", ""); err == nil {
		t.Fatal("validateExecutablePathFor windows accepted missing file")
	}
	if err := validateExecutablePathFor("windows", dir, "CRABBRO_BUN", ""); err == nil {
		t.Fatal("validateExecutablePathFor windows accepted directory")
	}
}

func TestOverrideValidation(t *testing.T) {
	requireUnixFake(t)
	dir := t.TempDir()
	valid := filepath.Join(dir, "custom-bun")
	if err := os.WriteFile(valid, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := validateOverride(valid)
	if err != nil {
		t.Fatalf("valid override rejected: %v", err)
	}
	if got != valid {
		t.Fatalf("valid override path = %q, want %q", got, valid)
	}

	t.Chdir(dir)
	got, err = validateOverride("custom-bun")
	if err != nil {
		t.Fatalf("relative override rejected: %v", err)
	}
	if got != valid {
		t.Fatalf("relative override resolved to %q, want %q", got, valid)
	}

	if _, err := validateOverride(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing override error = %v", err)
	}
	if _, err := validateOverride(dir); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("directory override error = %v", err)
	}
	nonExec := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(nonExec, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(nonExec, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateOverride(nonExec); err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Fatalf("non-executable override error = %v", err)
	}
}

func TestParseContentRange(t *testing.T) {
	start, end, total, err := parseContentRange("bytes 10-19/100")
	if err != nil || start != 10 || end != 19 || total != 100 {
		t.Fatalf("parseContentRange = %d, %d, %d, %v", start, end, total, err)
	}
	start, end, total, err = parseContentRange("bytes */100")
	if err != nil || start != -1 || end != -1 || total != 100 {
		t.Fatalf("parseContentRange unsatisfied = %d, %d, %d, %v", start, end, total, err)
	}
	for _, bad := range []string{"", "items 0-1/2", "bytes 5-4/10", "bytes 0-10/10", "bytes 0-1/", "bytes */x"} {
		if _, _, _, err := parseContentRange(bad); err == nil {
			t.Errorf("parseContentRange(%q) = nil error, want failure", bad)
		}
	}
}

func TestLooksLikeBunVersion(t *testing.T) {
	for _, value := range []string{"1.5.0", "2.0.1", "1.5.0-canary.1", "1.5.0+local"} {
		if !looksLikeBunVersion(value) {
			t.Errorf("looksLikeBunVersion(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "bun", "1", "1.5", "1.5.x", ".5.0", "1.5.0.1"} {
		if looksLikeBunVersion(value) {
			t.Errorf("looksLikeBunVersion(%q) = true, want false", value)
		}
	}
}

func TestDescribeTrialFailure(t *testing.T) {
	tests := []struct {
		err    error
		stderr string
		want   string
	}{
		{fmt.Errorf("fork/exec /x/bun: %w", syscall.ENOENT), "", "dynamic loader"},
		{errors.New("fork/exec /x/bun: permission denied"), "", "permission denied"},
		{errors.New("signal: illegal instruction"), "", "SIGILL"},
		{errors.New("exit status 9"), "Illegal instruction (core dumped)", "SIGILL"},
		{errors.New("exec format error"), "", "exec format error"},
		{errors.New("exit status 1"), "boom", "execution failed"},
	}
	for _, tt := range tests {
		got := describeTrialFailure(tt.err, tt.stderr)
		if !strings.Contains(strings.ToLower(got), strings.ToLower(tt.want)) {
			t.Errorf("describeTrialFailure(%v, %q) = %q, want substring %q", tt.err, tt.stderr, got, tt.want)
		}
	}
}

func TestSafeZipEntryName(t *testing.T) {
	for _, name := range []string{"bun", "bun-darwin-aarch64/bun", "nested/dir/bun.exe"} {
		if !safeZipEntryName(name) {
			t.Errorf("safeZipEntryName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "/bun", "../bun", "a/../../bun", "a/../bun", `a\bun`, "a//bun", "a/./bun"} {
		if safeZipEntryName(name) {
			t.Errorf("safeZipEntryName(%q) = true, want false", name)
		}
	}
}

func TestIsOwnedTempFile(t *testing.T) {
	for _, name := range []string{
		".crabbro-bun-download-123.part",
		".crabbro-bun-state-456.tmp",
		".crabbro-bun-stage-789.part",
	} {
		if !isOwnedTempFile(name) {
			t.Errorf("isOwnedTempFile(%q) = false, want true", name)
		}
	}
	for _, name := range []string{
		"foo.part",
		"bar.tmp",
		"state.json.tmp",
		".crabbro-bun-notes.tmp",
		".crabbro-bun-notes.txt",
		".crabbro-bun-download-notes.part",
		".crabbro-bun-download-.part",
		".crabbro-bun-state-.tmp",
		".crabbro-bun-stage-12a.part",
		"current.json.crabbro-tmp-123",
		".crabbro-bun-",
		"current.json",
		"bun",
	} {
		if isOwnedTempFile(name) {
			t.Errorf("isOwnedTempFile(%q) = true, want false", name)
		}
	}
}

func TestCleanupStaleOnlyRemovesCrabbroOwnedTemps(t *testing.T) {
	root := t.TempDir()
	versionsDir := filepath.Join(root, "versions", "1.5.0", "darwin-aarch64", "abcdef0123456789")
	if err := os.MkdirAll(versionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	owned := []string{
		filepath.Join(root, ".crabbro-bun-download-123456.part"),
		filepath.Join(root, ".crabbro-bun-state-234567.tmp"),
		filepath.Join(versionsDir, ".crabbro-bun-stage-345678.part"),
		filepath.Join(versionsDir, ".crabbro-bun-state-456789.tmp"),
	}
	unrelated := []string{
		filepath.Join(root, "foo.part"),
		filepath.Join(root, "bar.tmp"),
		filepath.Join(root, ".crabbro-bun-notes.tmp"),
		filepath.Join(root, ".crabbro-bun-download-notes.part"),
		filepath.Join(root, ".crabbro-bun-state-notes.tmp"),
		filepath.Join(root, "versions", "foo.part"),
		filepath.Join(versionsDir, "foo.part"),
		filepath.Join(versionsDir, "bar.tmp"),
	}
	for _, path := range append(append([]string{}, owned...), unrelated...) {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupStale(root); err != nil {
		t.Fatalf("cleanupStale: %v", err)
	}
	for _, path := range owned {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("owned temp file %s was not removed: %v", path, err)
		}
	}
	for _, path := range unrelated {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("unrelated file %s was removed or changed: %v", path, err)
		}
	}
}

func TestWaitForRetryHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForRetry(ctx, 1000); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitForRetry canceled = %v, want context.Canceled", err)
	}
	start := time.Now()
	if err := waitForRetry(context.Background(), 5); err != nil {
		t.Fatalf("waitForRetry = %v", err)
	}
	if time.Since(start) < 4*time.Millisecond {
		t.Fatal("waitForRetry returned before delay")
	}
}

func TestRootDirResolution(t *testing.T) {
	setupCleanEnv(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := NewManager(Options{}).rootDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".crabbro", "runtime", "bun"); root != want {
		t.Fatalf("default root = %q, want %q", root, want)
	}

	envRoot := filepath.Join(t.TempDir(), "env-bun")
	t.Setenv("CRABBRO_BUN_DIR", envRoot)
	root, err = NewManager(Options{}).rootDir()
	if err != nil || root != envRoot {
		t.Fatalf("CRABBRO_BUN_DIR root = %q, %v; want %q", root, err, envRoot)
	}

	optionRoot := filepath.Join(t.TempDir(), "option-bun")
	root, err = NewManager(Options{Dir: optionRoot}).rootDir()
	if err != nil || root != optionRoot {
		t.Fatalf("Options.Dir root = %q, %v; want %q", root, err, optionRoot)
	}
}

func TestSpecForPinnedVersionUsesEmbeddedChecksumAndReleaseURL(t *testing.T) {
	setupCleanEnv(t)
	target := testTarget(t)
	m := NewManager(Options{BaseURL: "https://downloads.example.test/releases/"})
	spec, err := m.specFor("", "", "")
	if err != nil {
		t.Fatalf("specFor pinned: %v", err)
	}
	if spec.Version != PinnedVersion || spec.Target != target.Target || spec.Archive != target.Archive {
		t.Fatalf("pinned spec = %+v", spec)
	}
	if spec.SHA256 != pinnedChecksums[target.Archive] {
		t.Fatalf("pinned spec SHA256 = %q, want embedded %q", spec.SHA256, pinnedChecksums[target.Archive])
	}
	wantURL := "https://downloads.example.test/releases/bun-v" + PinnedVersion + "/" + target.Archive
	if spec.URL != wantURL {
		t.Fatalf("pinned spec URL = %q, want %q", spec.URL, wantURL)
	}
	if _, err := m.specFor("1.5.0-other", "", ""); err == nil || !strings.Contains(err.Error(), "explicit SHA-256") {
		t.Fatalf("custom version without checksum error = %v", err)
	}
	if _, err := m.specFor("1.5.0-other", strings.Repeat("a", 64), "ftp://example.test/bun.zip"); err == nil {
		t.Fatal("non-http download URL must fail")
	}
}
