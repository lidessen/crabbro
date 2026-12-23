package shared

import "path/filepath"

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
