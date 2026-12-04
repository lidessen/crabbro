// Package configstage provides file staging primitives for configuration stores.
package configstage

import (
	"os"
	"path/filepath"
)

func WriteDraft(dir, id string, body []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(dir, id, id+".yaml.draft", body)
}

func ReadDraftOrLive(dir, id string) (string, []byte, error) {
	path := filepath.Join(dir, id+".yaml")
	draft := filepath.Join(dir, id+".yaml.draft")
	if _, err := os.Stat(draft); err == nil {
		path = draft
	}
	body, err := os.ReadFile(path)
	return path, body, err
}

func DiscardDraft(dir, id string) error { return os.Remove(filepath.Join(dir, id+".yaml.draft")) }

func CommitFile(dir, id string, validate func(string, []byte) error) error {
	body, err := os.ReadFile(filepath.Join(dir, id+".yaml.draft"))
	if err != nil {
		return err
	}
	if err := validate(id+".yaml.draft", body); err != nil {
		return err
	}
	if err := writeAtomic(dir, id, id+".yaml", body); err != nil {
		return err
	}
	return DiscardDraft(dir, id)
}

func writeAtomic(dir, id, name string, body []byte) error {
	f, err := os.CreateTemp(dir, "."+id+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}
