package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreWriteTightensExistingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := New(dir).Set("key", "value"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}
}

func TestStoreReadsRejectLooseDirectoryWithoutChmod(t *testing.T) {
	for _, operation := range []string{"get", "list", "has", "delete"} {
		t.Run(operation, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "secrets")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "key"), []byte("value"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			s := New(dir)
			var err error
			switch operation {
			case "get":
				_, err = s.Get("key")
			case "list":
				_, err = s.List()
			case "has":
				if s.Has("key") {
					t.Fatal("Has reported true for insecure directory")
				}
				return
			case "delete":
				err = s.Delete("key")
			}
			if err == nil {
				t.Fatal("expected security error for loose directory permissions")
			}
			if !strings.Contains(err.Error(), "chmod 700") {
				t.Fatalf("error = %v, want chmod 700 hint", err)
			}
			if strings.Contains(err.Error(), "value") {
				t.Fatalf("error leaked secret value: %v", err)
			}
			info, statErr := os.Stat(dir)
			if statErr != nil {
				t.Fatal(statErr)
			}
			if got := info.Mode().Perm(); got != 0o755 {
				t.Fatalf("read path silently changed directory mode to %o", got)
			}
		})
	}
}

func TestStoreRejectsLooseSecretFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "key")
	if err := os.WriteFile(path, []byte("super-secret-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(dir)
	for _, read := range []func() error{
		func() error { _, err := s.Get("key"); return err },
		func() error { _, err := s.List(); return err },
	} {
		err := read()
		if err == nil {
			t.Fatal("expected security error for loose secret file")
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("error = %v, want chmod 600 hint", err)
		}
		if strings.Contains(err.Error(), "super-secret-value") {
			t.Fatalf("error leaked secret value: %v", err)
		}
	}
	if s.Has("key") {
		t.Fatal("Has reported true for loose secret file")
	}
	// Reading must not repair permissions silently.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("read path silently changed file mode to %o", got)
	}
}

func TestStoreRejectsSymlinkSecretRead(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "secrets")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "sym")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir).Get("sym"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("Get symlink error = %v", err)
	}
}
