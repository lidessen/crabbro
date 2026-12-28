package bunruntime

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const maxBinarySize int64 = 512 << 20

func (m *Manager) installLocked(ctx context.Context, root string, state State, spec candidateSpec) (State, error) {
	dest := installPath(root, spec)
	versionsDir := filepath.Join(root, "versions")
	destDir := filepath.Dir(dest)
	destExisted := fileExists(dest)

	archivePath, err := m.downloadArchive(ctx, root, spec.URL, spec.SHA256)
	if err != nil {
		return state, err
	}
	defer os.Remove(archivePath)

	partPath, err := stageBinary(archivePath, dest, spec.BinaryName)
	if err != nil {
		pruneEmptyDirs(destDir, versionsDir)
		return state, fmt.Errorf("extract Bun %s: %w", spec.Version, err)
	}
	// The archive is no longer needed once the binary is staged; remove it
	// before the trial run so failures cannot leave a large temp archive.
	_ = os.Remove(archivePath)
	partPending := true
	defer func() {
		if partPending {
			_ = os.Remove(partPath)
			pruneEmptyDirs(destDir, versionsDir)
		}
	}()

	if err := m.runTrial(ctx, partPath, spec.Target); err != nil {
		return state, err
	}
	if err := replaceFile(partPath, dest); err != nil {
		return state, fmt.Errorf("install Bun binary %s: %w", dest, err)
	}
	partPending = false
	_ = syncDir(destDir)

	now := time.Now().UTC()
	inst := Installation{
		Version:    spec.Version,
		Target:     spec.Target,
		SHA256:     spec.SHA256,
		Path:       dest,
		VerifiedAt: now,
	}
	next := state
	if state.Current != nil && !sameInstall(state.Current, &inst) && workingInstall(state.Current) {
		next.Previous = state.Current
	}
	next.Current = &inst
	next.LastError = ""
	next.UpdatedAt = now
	if err := writeStateAtomic(stateFile(root), next); err != nil {
		if !destExisted {
			_ = os.Remove(dest)
			pruneEmptyDirs(destDir, versionsDir)
		}
		return state, fmt.Errorf("save Bun runtime state: %w", err)
	}
	return next, nil
}

// stageBinary extracts only the Bun binary from archivePath into
// <dest>.part. Entry names are never used as filesystem paths, so archive
// traversal entries cannot escape the destination directory.
func stageBinary(archivePath, dest, binaryName string) (string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", fmt.Errorf("open Bun zip archive: %w", err)
	}
	defer zr.Close()

	entry, err := findBinaryEntry(&zr.Reader, binaryName)
	if err != nil {
		return "", err
	}
	if entry.UncompressedSize64 > uint64(maxBinarySize) {
		return "", fmt.Errorf("Bun binary %s is too large: %d bytes exceeds %d", entry.Name, entry.UncompressedSize64, maxBinarySize)
	}
	rc, err := entry.Open()
	if err != nil {
		return "", fmt.Errorf("open Bun binary entry %s: %w", entry.Name, err)
	}
	defer rc.Close()

	destDir := filepath.Dir(dest)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("create Bun version directory %s: %w", destDir, err)
	}
	f, err := os.CreateTemp(destDir, ".crabbro-bun-stage-*.part")
	if err != nil {
		return "", fmt.Errorf("create Bun binary staging file in %s: %w", destDir, err)
	}
	part := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(part)
		}
	}()

	buf := make([]byte, downloadBufferSize)
	written, err := io.CopyBuffer(f, io.LimitReader(rc, maxBinarySize+1), buf)
	if err != nil {
		return "", fmt.Errorf("extract Bun binary %s: %w", entry.Name, err)
	}
	if written > maxBinarySize {
		return "", fmt.Errorf("Bun binary %s is too large: exceeds %d bytes", entry.Name, maxBinarySize)
	}
	if err := f.Chmod(0o755); err != nil {
		return "", fmt.Errorf("chmod Bun binary staging file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("fsync Bun binary staging file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close Bun binary staging file: %w", err)
	}
	ok = true
	return part, nil
}

func findBinaryEntry(zr *zip.Reader, binaryName string) (*zip.File, error) {
	var match *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !safeZipEntryName(f.Name) {
			continue
		}
		if path.Base(f.Name) != binaryName {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("Bun binary entry %q is a symlink, refusing to extract", f.Name)
		}
		if match != nil {
			return nil, fmt.Errorf("zip archive contains multiple %s entries (%q and %q)", binaryName, match.Name, f.Name)
		}
		match = f
	}
	if match == nil {
		return nil, fmt.Errorf("zip archive does not contain a safe %s entry", binaryName)
	}
	return match, nil
}

func safeZipEntryName(name string) bool {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") {
		return false
	}
	if strings.HasPrefix(name, "/") || path.IsAbs(name) {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	return name != "." && name != ".." && !strings.HasPrefix(name, "../")
}
