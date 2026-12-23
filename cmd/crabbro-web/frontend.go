package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"golang.org/x/net/html"
)

// validateFrontend checks the entry point and the assets Vite references.
// It runs both in the desktop build and before opening a window.
func validateFrontend(frontend fs.FS) error {
	index, err := fs.ReadFile(frontend, "index.html")
	if err != nil {
		return fmt.Errorf("frontend index: %w", err)
	}
	tokenizer := html.NewTokenizer(strings.NewReader(string(index)))
	scripts := 0
	for tokenizer.Next() != html.ErrorToken {
		token := tokenizer.Token()
		if token.Type != html.StartTagToken && token.Type != html.SelfClosingTagToken {
			continue
		}
		for _, attr := range token.Attr {
			if !(token.Data == "script" && attr.Key == "src" || token.Data == "link" && attr.Key == "href") {
				continue
			}
			name := strings.TrimPrefix(attr.Val, "/")
			data, err := fs.ReadFile(frontend, name)
			if err != nil || len(data) == 0 {
				return fmt.Errorf("frontend asset %q is missing or empty", name)
			}
			if token.Data == "script" {
				scripts++
			}
		}
	}
	if scripts == 0 {
		return fmt.Errorf("frontend index has no script entry")
	}
	// Fresh desktop builds include Vite's manifest, accounting for chunks
	// and other assets that are loaded indirectly by the entry script.
	manifest, err := fs.ReadFile(frontend, ".vite/manifest.json")
	if err == nil {
		var entries map[string]struct {
			File   string
			CSS    []string
			Assets []string
		}
		if err := json.Unmarshal(manifest, &entries); err != nil || len(entries) == 0 {
			return fmt.Errorf("invalid frontend manifest")
		}
		for _, entry := range entries {
			for _, name := range append(append([]string{entry.File}, entry.CSS...), entry.Assets...) {
				data, err := fs.ReadFile(frontend, name)
				if err != nil || len(data) == 0 {
					return fmt.Errorf("frontend manifest asset %q is missing or empty", name)
				}
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return fs.WalkDir(frontend, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			return fmt.Errorf("frontend asset %q is empty", path)
		}
		return nil
	})
}
