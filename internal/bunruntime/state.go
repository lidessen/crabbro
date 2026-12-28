package bunruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const stateFileName = "current.json"

const (
	stateTempPattern    = ".crabbro-bun-state-*.tmp"
	downloadTempPattern = ".crabbro-bun-download-*.part"
	stageTempPattern    = ".crabbro-bun-stage-*.part"
)

func stateFile(root string) string {
	return filepath.Join(root, stateFileName)
}

func loadState(path string) (State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("read Bun runtime state %s: %w", path, err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, fmt.Errorf("parse Bun runtime state %s: %w", path, err)
	}
	return state, nil
}

func writeStateAtomic(path string, state State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, stateTempPattern)
	if err != nil {
		return fmt.Errorf("create temporary Bun runtime state: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temporary Bun runtime state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary Bun runtime state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temporary Bun runtime state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary Bun runtime state: %w", err)
	}
	if err := replaceFile(tmpName, path); err != nil {
		return fmt.Errorf("replace Bun runtime state: %w", err)
	}
	cleanup = false
	_ = syncDir(dir)
	return nil
}

func installPath(root string, spec candidateSpec) string {
	return filepath.Join(root, "versions", spec.Version, spec.Target, digestKey(spec.SHA256), spec.BinaryName)
}

// digestKey scopes a binary path to its verified archive digest so a re-install
// with different contents can never overwrite an active binary in place.
func digestKey(sha string) string {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) > 16 {
		return sha[:16]
	}
	return sha
}

func matchesInstallation(inst *Installation, spec candidateSpec, dest string) bool {
	if inst == nil {
		return false
	}
	if inst.Version != spec.Version || inst.Target != spec.Target {
		return false
	}
	if filepath.Clean(inst.Path) != filepath.Clean(dest) {
		return false
	}
	if inst.SHA256 != "" && !equalDigest(inst.SHA256, spec.SHA256) {
		return false
	}
	return true
}

func sameInstall(a, b *Installation) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Version == b.Version && a.Target == b.Target && filepath.Clean(a.Path) == filepath.Clean(b.Path)
}

func cleanupStale(root string) error {
	var firstErr error
	removeOwned := func(path string) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = fmt.Errorf("remove stale Bun runtime file %s: %w", path, err)
		}
	}

	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = fmt.Errorf("scan Bun runtime directory %s: %w", root, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && isOwnedTempFile(entry.Name()) {
			removeOwned(filepath.Join(root, entry.Name()))
		}
	}

	versions := filepath.Join(root, "versions")
	err = filepath.WalkDir(versions, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("scan Bun runtime directory %s: %w", versions, walkErr)
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if isOwnedTempFile(entry.Name()) {
			removeOwned(path)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
		firstErr = fmt.Errorf("scan Bun runtime directory %s: %w", versions, err)
	}
	return firstErr
}

// isOwnedTempFile recognizes only the exact temp name formats created by
// os.CreateTemp with this package's patterns.
func isOwnedTempFile(name string) bool {
	return matchesTempPattern(name, downloadTempPattern) ||
		matchesTempPattern(name, stageTempPattern) ||
		matchesTempPattern(name, stateTempPattern)
}

func matchesTempPattern(name, pattern string) bool {
	star := strings.LastIndexByte(pattern, '*')
	if star < 0 {
		return name == pattern
	}
	prefix, suffix := pattern[:star], pattern[star+1:]
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return false
	}
	if len(name) <= len(prefix)+len(suffix) {
		return false
	}
	for i := len(prefix); i < len(name)-len(suffix); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}
