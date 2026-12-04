package configstage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDraftAndCommit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "configs")
	live := filepath.Join(dir, "sample.yaml")
	draft := live + ".draft"
	if err := WriteDraft(dir, "sample", []byte("draft")); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o700, draft: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Fatalf("%s mode = %o, want %o", path, info.Mode().Perm(), mode)
		}
	}
	if err := os.WriteFile(live, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, body, err := ReadDraftOrLive(dir, "sample")
	if err != nil || path != draft || string(body) != "draft" {
		t.Fatalf("read = %q %q %v", path, body, err)
	}
	rejected := errors.New("rejected")
	err = CommitFile(dir, "sample", func(name string, body []byte) error {
		if name != "sample.yaml.draft" || string(body) != "draft" {
			t.Fatalf("validation = %q %q", name, body)
		}
		return rejected
	})
	if !errors.Is(err, rejected) {
		t.Fatalf("commit error = %v", err)
	}
	for path, want := range map[string]string{live: "live", draft: "draft"} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != want {
			t.Fatalf("%s = %q %v", path, body, err)
		}
	}
	if err := CommitFile(dir, "sample", func(string, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(draft); !os.IsNotExist(err) {
		t.Fatalf("draft remains: %v", err)
	}
	path, body, err = ReadDraftOrLive(dir, "sample")
	if err != nil || path != live || string(body) != "draft" {
		t.Fatalf("live = %q %q %v", path, body, err)
	}
	info, err := os.Stat(live)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("live mode: %v %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected entries: %v %v", entries, err)
	}
}

func TestDiscardAndMissing(t *testing.T) {
	dir := t.TempDir()
	if err := DiscardDraft(dir, "sample"); !os.IsNotExist(err) {
		t.Fatalf("missing discard = %v", err)
	}
	if err := CommitFile(dir, "sample", func(string, []byte) error { t.Fatal("validated missing draft"); return nil }); !os.IsNotExist(err) {
		t.Fatalf("missing commit = %v", err)
	}
	path, _, err := ReadDraftOrLive(dir, "sample")
	if !os.IsNotExist(err) || path != filepath.Join(dir, "sample.yaml") {
		t.Fatalf("missing read = %q %v", path, err)
	}
	if err := WriteDraft(dir, "sample", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WriteDraft(dir, "sample", []byte("two")); err != nil {
		t.Fatal(err)
	}
	_, body, err := ReadDraftOrLive(dir, "sample")
	if err != nil || string(body) != "two" {
		t.Fatalf("replacement = %q %v", body, err)
	}
	if err := DiscardDraft(dir, "sample"); err != nil {
		t.Fatal(err)
	}
	if err := DiscardDraft(dir, "sample"); !os.IsNotExist(err) {
		t.Fatalf("discard again = %v", err)
	}
}
