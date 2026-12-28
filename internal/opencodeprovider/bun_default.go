package opencodeprovider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrNoBun is returned when no usable Bun binary can be located.
var ErrNoBun = errors.New("bun is not installed")

// BunEnsurer resolves an absolute path to a Bun binary. Tests inject a
// deterministic implementation through WithBunEnsurer.
type BunEnsurer func(ctx context.Context) (string, error)

// defaultEnsureBun locates Bun via CRABBRO_BUN_BIN (used by tests), then PATH,
// then the conventional ~/.bun/bin/bun install location.
//
// This single function is the swap point for internal/bunruntime.Ensure(ctx)
// once the managed Bun runtime lands; no other code in this package needs to
// know how Bun is provisioned.
func defaultEnsureBun(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if override := strings.TrimSpace(os.Getenv("CRABBRO_BUN_BIN")); override != "" {
		if p, err := exec.LookPath(override); err == nil {
			return p, nil
		}
		if isExecutableFile(override) {
			return override, nil
		}
		return "", fmt.Errorf("%w: CRABBRO_BUN_BIN=%q is not executable", ErrNoBun, override)
	}
	if p, err := exec.LookPath("bun"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".bun", "bin", "bun")
		if isExecutableFile(candidate) {
			return candidate, nil
		}
	}
	return "", ErrNoBun
}

func isExecutableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode().Perm()&0o111 != 0
}
