package shared

import (
	"path/filepath"
	"testing"
)

func TestHomeDirPrecedence(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv(EnvHome, "")
	if got := HomeDir(); got != filepath.Join(userHome, ".crabbro") {
		t.Fatalf("default HomeDir = %q", got)
	}
	custom := t.TempDir()
	t.Setenv(EnvHome, custom)
	if got := HomeDir(); got != custom {
		t.Fatalf("CRABBRO_HOME HomeDir = %q, want %q", got, custom)
	}
	if got := DefaultUDSPathForHome(); got != filepath.Join(custom, "proxy.sock") {
		t.Fatalf("DefaultUDSPathForHome = %q", got)
	}
	t.Setenv(EnvHome, "  ")
	if got := HomeDir(); got != filepath.Join(userHome, ".crabbro") {
		t.Fatalf("blank CRABBRO_HOME fallback = %q", got)
	}
}
