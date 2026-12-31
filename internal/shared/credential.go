package shared

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// DefaultMaxCredentialFileBytes bounds credential files read by the CLI and
// daemon so a malformed file cannot exhaust memory.
const DefaultMaxCredentialFileBytes = 64 << 10

// ReadCredentialFile reads a trimmed secret value from path. The file must be
// a regular file (symlinks are rejected) that is not accessible by group or
// other users (mode & 0077 == 0). Permission violations fail closed with an
// actionable chmod 600 hint. A missing file returns an error wrapping
// os.ErrNotExist so callers can distinguish an optional file.
func ReadCredentialFile(path, kind string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxCredentialFileBytes
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", kind, path, err)
	}
	if err := validateCredentialMode(kind, path, info.Mode()); err != nil {
		return "", err
	}
	if info.Size() > maxBytes {
		return "", fmt.Errorf("%s %s exceeds %d bytes", kind, path, maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s %s: %w", kind, path, err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s %s: %w", kind, path, err)
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return "", fmt.Errorf("%s %s changed while opening", kind, path)
	}
	if err := validateCredentialMode(kind, path, opened.Mode()); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read %s %s: %w", kind, path, err)
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("%s %s exceeds %d bytes", kind, path, maxBytes)
	}
	return strings.TrimSpace(string(data)), nil
}

// CheckCredentialFile verifies path exists as a regular, owner-only file
// without reading its contents.
func CheckCredentialFile(path, kind string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s %s: %w", kind, path, err)
	}
	if err := validateCredentialMode(kind, path, info.Mode()); err != nil {
		return err
	}
	return nil
}

func validateCredentialMode(kind, path string, mode os.FileMode) error {
	if mode&os.ModeSymlink != 0 || !mode.IsRegular() {
		return fmt.Errorf("%s %s must be a regular file (symlinks are rejected)", kind, path)
	}
	if perm := mode.Perm(); perm&0o077 != 0 {
		return fmt.Errorf("security error: %s %s has insecure permissions %04o (group/other access); run: chmod 600 %s", kind, path, perm, path)
	}
	return nil
}
