package bunruntime

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

type platformTarget struct {
	Archive    string
	Target     string
	BinaryName string
}

func currentPlatformTarget() (platformTarget, error) {
	musl := false
	if runtime.GOOS == "linux" {
		musl = detectMusl()
	}
	return selectPlatformTarget(runtime.GOOS, runtime.GOARCH, musl)
}

func selectPlatformTarget(goos, goarch string, musl bool) (platformTarget, error) {
	var archive string
	switch goos + "/" + goarch {
	case "darwin/arm64":
		archive = "bun-darwin-aarch64.zip"
	case "darwin/amd64":
		archive = "bun-darwin-x64.zip"
	case "linux/arm64":
		if musl {
			archive = "bun-linux-aarch64-musl.zip"
		} else {
			archive = "bun-linux-aarch64.zip"
		}
	case "linux/amd64":
		// Baseline builds avoid AVX2 instructions and work on broader CPUs.
		if musl {
			archive = "bun-linux-x64-musl-baseline.zip"
		} else {
			archive = "bun-linux-x64-baseline.zip"
		}
	case "windows/amd64":
		archive = "bun-windows-x64-baseline.zip"
	case "windows/arm64":
		archive = "bun-windows-aarch64.zip"
	default:
		return platformTarget{}, fmt.Errorf("unsupported platform %s/%s for managed Bun", goos, goarch)
	}
	return platformTargetFromArchive(archive), nil
}

func platformTargetFromArchive(archive string) platformTarget {
	target := strings.TrimSuffix(strings.TrimPrefix(archive, "bun-"), ".zip")
	binary := "bun"
	if strings.HasPrefix(target, "windows-") {
		binary = "bun.exe"
	}
	return platformTarget{Archive: archive, Target: target, BinaryName: binary}
}

func detectMusl() bool {
	// Prefer the interpreter of the current process (then init) because a
	// glibc system may also have a musl loader installed for other binaries.
	for _, exe := range []string{"/proc/self/exe", "/proc/1/exe"} {
		if interpreter, ok := elfInterpreter(exe); ok {
			return isMuslInterpreter(interpreter)
		}
	}
	for _, pattern := range []string{"/lib/ld-musl-*", "/usr/lib/ld-musl-*"} {
		if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
			return true
		}
	}
	return false
}

func elfInterpreter(path string) (string, bool) {
	f, err := elf.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(prog.Open())
		if err != nil {
			return "", false
		}
		data = bytes.TrimRight(data, "\x00")
		if len(data) == 0 {
			return "", false
		}
		return string(data), true
	}
	return "", false
}

func isMuslInterpreter(interpreter string) bool {
	return strings.Contains(filepath.Base(interpreter), "musl")
}

func bunOverride() (string, bool, error) {
	raw, ok := os.LookupEnv("CRABBRO_BUN")
	if !ok || raw == "" {
		return "", false, nil
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false, fmt.Errorf("CRABBRO_BUN is set to whitespace only; provide a path to an executable Bun binary or unset it")
	}
	return value, true, nil
}

func validateOverride(value string) (string, error) {
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("CRABBRO_BUN=%q: resolve absolute path: %w", value, err)
	}
	if err := validateExecutablePath(abs, "CRABBRO_BUN"); err != nil {
		return "", err
	}
	return abs, nil
}

func workingInstall(inst *Installation) bool {
	if inst == nil || strings.TrimSpace(inst.Path) == "" {
		return false
	}
	return isExecutableFile(inst.Path) == nil
}

func isExecutableFile(path string) error {
	return validateExecutablePath(path, "Bun binary")
}

func validateExecutablePath(path, label string) error {
	return validateExecutablePathFor(runtime.GOOS, path, label, os.Getenv("PATHEXT"))
}

func validateExecutablePathFor(goos, path, label, pathext string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s %s does not exist", label, path)
		}
		return fmt.Errorf("%s %s: %w", label, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s %s is a directory, not an executable file", label, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s %s is not a regular file", label, path)
	}
	if goos == "windows" {
		if !isWindowsExecutableName(path, pathext) {
			return fmt.Errorf("%s %s is not executable: expected a Windows executable extension (.exe, .cmd, .bat, .com, or PATHEXT)", label, path)
		}
		return nil
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s %s is not executable (mode %o)", label, path, info.Mode().Perm())
	}
	return nil
}

func isWindowsExecutableName(name, pathext string) bool {
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(name, "\\", "/")))
	if ext == "" {
		return false
	}
	switch ext {
	case ".exe", ".cmd", ".bat", ".com":
		return true
	}
	for _, candidate := range strings.Split(pathext, ";") {
		candidate = strings.TrimSpace(strings.ToLower(candidate))
		if candidate == "" {
			continue
		}
		if !strings.HasPrefix(candidate, ".") {
			candidate = "." + candidate
		}
		if ext == candidate {
			return true
		}
	}
	return false
}
