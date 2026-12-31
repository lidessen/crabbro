package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

// rejectPlaintextAPITokenFlag fails when the process args contain a plaintext
// --api-token value, which would be visible in the process argument list.
func rejectPlaintextAPITokenFlag(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--api-token" || arg == "-api-token" ||
			strings.HasPrefix(arg, "--api-token=") || strings.HasPrefix(arg, "-api-token=") {
			return fmt.Errorf("plaintext --api-token is rejected because credentials in argv are visible to other processes; use --api-token-file <path> or the CRABBRO_API_TOKEN environment variable")
		}
	}
	return nil
}

// resolveWebAPITokenChecked resolves the desktop control API token and rejects
// an explicitly supplied empty --api-token-file instead of falling through to
// lower-priority credential sources.
func resolveWebAPITokenChecked(udsPath, tokenFile string, tokenFileExplicit bool, getenv func(string) string) (string, error) {
	if tokenFileExplicit && strings.TrimSpace(tokenFile) == "" {
		return "", fmt.Errorf("--api-token-file requires a non-empty path")
	}
	return resolveWebAPIToken(udsPath, tokenFile, getenv)
}

// resolveWebAPIToken resolves the control API token for the desktop host:
// --api-token-file > CRABBRO_API_TOKEN > api.token next to the socket.
// Token files fail closed when group/other permissions are present.
func resolveWebAPIToken(udsPath, tokenFile string, getenv func(string) string) (string, error) {
	if strings.TrimSpace(tokenFile) != "" {
		path := expandWebPath(strings.TrimSpace(tokenFile))
		tok, err := shared.ReadCredentialFile(path, "api token file", shared.DefaultMaxCredentialFileBytes)
		if err != nil {
			return "", fmt.Errorf("--api-token-file: %w", err)
		}
		if tok == "" {
			return "", fmt.Errorf("--api-token-file: api token file %s is empty", path)
		}
		return tok, nil
	}
	if getenv != nil {
		if env := strings.TrimSpace(getenv("CRABBRO_API_TOKEN")); env != "" {
			return env, nil
		}
	}
	if strings.TrimSpace(udsPath) == "" {
		return "", nil
	}
	path := filepath.Join(filepath.Dir(udsPath), "api.token")
	tok, err := shared.ReadCredentialFile(path, "api token file", shared.DefaultMaxCredentialFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return tok, nil
}

func expandWebPath(path string) string {
	if len(path) > 1 && path[0] == '~' {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}
