// Package secret manages operator credentials on disk (mode 0600) and
// provides redaction helpers so secret values never enter captures, logs,
// traces, or SSE events.
package secret

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	// ErrInvalidRef is returned when a secret reference violates naming rules.
	ErrInvalidRef = errors.New("invalid secret ref")
	// ErrNotFound is returned when a requested secret file does not exist.
	ErrNotFound = os.ErrNotExist

	refPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Summary describes a stored secret without revealing its contents.
type Summary struct {
	Name      string
	UpdatedAt time.Time
	SizeBytes int64
}

// Store reads and writes mode-0600 credential files under Dir.
type Store struct {
	Dir string
}

// New creates a Store rooted at dir (typically ~/.crabbro/secrets).
func New(dir string) *Store {
	return &Store{Dir: dir}
}

// ValidRef checks that ref is a safe single-component credential name.
func ValidRef(ref string) error {
	if !refPattern.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	return nil
}

// checkDirSecure validates the store directory without modifying it. Reads
// fail closed when the directory is accessible by group or other users.
func (s *Store) checkDirSecure() error {
	fi, err := os.Lstat(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("secret store path is not a directory")
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("security error: secret directory %s has insecure permissions %04o (group/other access); run: chmod 700 %s and chmod 600 for secret files", s.Dir, perm, s.Dir)
	}
	return nil
}

// ensureDirForWrite creates the store directory at 0700 and tightens an
// existing directory as part of an explicit write operation. Read paths never
// call this and never chmod.
func (s *Store) ensureDirForWrite() error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(s.Dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("secret store path is not a directory")
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(s.Dir, 0o700); err != nil {
			return fmt.Errorf("protect secret directory %s: %w", s.Dir, err)
		}
	}
	return nil
}

func (s *Store) validateRef(ref string) (string, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return "", fmt.Errorf("secret store is not configured")
	}
	if err := ValidRef(ref); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, ref), nil
}

func (s *Store) pathForWrite(ref string) (string, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return "", fmt.Errorf("secret store is not configured")
	}
	if err := ValidRef(ref); err != nil {
		return "", err
	}
	if err := s.ensureDirForWrite(); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, ref), nil
}

func validateSecretFile(ref, path string, mode os.FileMode) error {
	if mode&os.ModeSymlink != 0 || !mode.IsRegular() {
		return fmt.Errorf("secret %q is not a regular file", ref)
	}
	if perm := mode.Perm(); perm&0o077 != 0 {
		return fmt.Errorf("security error: secret %q at %s has insecure permissions %04o (group/other access); run: chmod 600 %s", ref, path, perm, path)
	}
	return nil
}

// Get reads the trimmed secret value for ref. Symlinks and loose permissions
// are rejected without modifying file or directory modes. A missing file
// returns os.ErrNotExist even when the directory itself has loose permissions,
// because no secret value is read.
func (s *Store) Get(ref string) (string, error) {
	p, err := s.validateRef(ref)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if err := s.checkDirSecure(); err != nil {
		return "", err
	}
	if err := validateSecretFile(ref, p, fi.Mode()); err != nil {
		return "", err
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(fi, opened) {
		return "", fmt.Errorf("secret %q changed while opening", ref)
	}
	if err := validateSecretFile(ref, p, opened.Mode()); err != nil {
		return "", err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Set atomically writes value for ref with mode 0600 inside a mode-0700 directory.
func (s *Store) Set(ref, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("secret value cannot be empty")
	}
	p, err := s.pathForWrite(ref)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(p); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return fmt.Errorf("secret path %q is not a regular file", ref)
		}
	}
	tmp, err := os.CreateTemp(s.Dir, "."+ref+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(value); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, p); err != nil {
		return err
	}
	cleanup = false
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Delete removes the stored secret for ref.
func (s *Store) Delete(ref string) error {
	p, err := s.validateRef(ref)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if err := s.checkDirSecure(); err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("secret %q is not a regular file", ref)
	}
	return os.Remove(p)
}

// Has reports whether ref exists as a secure regular file in the store.
func (s *Store) Has(ref string) bool {
	p, err := s.validateRef(ref)
	if err != nil {
		return false
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if s.checkDirSecure() != nil {
		return false
	}
	return validateSecretFile(ref, p, fi.Mode()) == nil
}

// List returns metadata for all stored secrets without reading values.
func (s *Store) List() ([]Summary, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return nil, nil
	}
	if err := s.checkDirSecure(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Summary{}, nil
		}
		return nil, err
	}
	out := make([]Summary, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || ValidRef(name) != nil {
			continue
		}
		path := filepath.Join(s.Dir, name)
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if err := validateSecretFile(name, path, fi.Mode()); err != nil {
			return nil, err
		}
		out = append(out, Summary{
			Name:      name,
			UpdatedAt: fi.ModTime().UTC(),
			SizeBytes: fi.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AllValues returns all non-empty secret values currently in the store for
// scrubbing. Any store or read error is returned so callers fail closed rather
// than scrubbing with an incomplete secret list.
func (s *Store) AllValues() ([]string, error) {
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, item := range list {
		v, err := s.Get(item.Name)
		if err != nil {
			return nil, fmt.Errorf("read secret %q: %w", item.Name, err)
		}
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}
