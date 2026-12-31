package shared

import (
	"os"
	"path/filepath"
	"strings"
)

// EnvHome is the single directory override for all Crabbro state. When set to
// a non-empty path it replaces the platform default (~/.crabbro) and derives
// config, state, cache, secret, rule, plugin, and certificate paths beneath it.
const EnvHome = "CRABBRO_HOME"

// DefaultHomeDir returns the platform default Crabbro home directory
// (~/.crabbro) with ~ expanded to the current user's home directory. This
// legacy hidden directory is Crabbro's documented platform default on all
// supported platforms; CRABBRO_HOME overrides it as a single unit.
func DefaultHomeDir() string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".crabbro")
	}
	return "~/.crabbro"
}

// HomeDir returns the effective Crabbro home directory. A non-empty
// CRABBRO_HOME value takes precedence over the platform default. Empty or
// whitespace-only CRABBRO_HOME values are treated as unset.
func HomeDir() string {
	if raw, ok := os.LookupEnv(EnvHome); ok {
		if v := strings.TrimSpace(raw); v != "" {
			return expandUserHome(v)
		}
	}
	return DefaultHomeDir()
}

// HomePath joins path elements beneath the effective Crabbro home directory.
func HomePath(parts ...string) string {
	all := append([]string{HomeDir()}, parts...)
	return filepath.Join(all...)
}

// DefaultUDSPathForHome returns the control API socket path under the
// effective Crabbro home directory.
func DefaultUDSPathForHome() string {
	return HomePath("proxy.sock")
}

func expandUserHome(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// LaunchAgentLogDir returns the directory where the macOS LaunchAgent writes
// crabbrod stdout and stderr logs.
func LaunchAgentLogDir(home string) string {
	return filepath.Join(home, "Library", "Logs", "crabbro")
}

// DaemonLogPaths returns the known managed crabbrod log files. crabbrod enables
// rotation only when its inherited stderr refers to one of these files, leaving
// foreground terminals and custom redirections untouched.
func DaemonLogPaths(udsDir, home string) []string {
	paths := []string{filepath.Join(udsDir, "crabbrod.log")}
	if home != "" {
		logDir := LaunchAgentLogDir(home)
		paths = append(paths,
			filepath.Join(logDir, "crabbrod.log"),
			filepath.Join(logDir, "crabbrod.err.log"),
		)
	}
	return paths
}
