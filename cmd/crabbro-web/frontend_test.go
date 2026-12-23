package main

import (
	"testing"
	"testing/fstest"
)

func TestInvalidFrontend(t *testing.T) {
	for _, files := range []fstest.MapFS{
		{},
		{"index.html": {Data: []byte("<html></html>")}},
		{"index.html": {Data: []byte("<script src='/assets/app.js'></script>")}},
		{"index.html": {Data: []byte("<script src='/assets/app.js'></script>")}, "assets/app.js": {}},
		{
			"index.html":          {Data: []byte("<script src='/assets/app.js'></script>")},
			"assets/app.js":       {Data: []byte("console.log(1)")},
			".vite/manifest.json": {Data: []byte(`{"chunk":{"file":"assets/chunk.js"}}`)},
		},
	} {
		if err := validateFrontend(files); err == nil {
			t.Fatal("accepted invalid frontend")
		}
	}
}
