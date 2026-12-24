package main

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestDesktopIconPolicy(t *testing.T) {
	// Check both platform paths without opening a native window or changing the Dock.
	source, err := os.ReadFile("desktop.go")
	if err != nil {
		t.Fatal(err)
	}
	code := string(source)
	if strings.Count(code, ".SetIcon(") != 1 ||
		!strings.Contains(code, `enableTray: runtime.GOOS == "darwin"`) ||
		!strings.Contains(code, "if !opts.enableTray {\n\t\t_ = w.SetIcon(logoPNG)\n\t\treturn cleanup\n\t}") {
		t.Fatal("only non-macOS windows should override the application icon")
	}
}

func TestEmbeddedBrand(t *testing.T) {
	original, err := os.ReadFile("logo.png")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("data:image/png;base64," + base64.StdEncoding.EncodeToString(original))
	files, err := fs.Glob(frontend, "dist/assets/*.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := frontend.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, want) {
			return
		}
	}
	t.Fatal("embedded frontend is missing the original Crabbro logo")
}
