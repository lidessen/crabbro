package inspect

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedSchemaMatchesTopLevel(t *testing.T) {
	root, err := os.ReadFile(filepath.Join("..", "..", "schemas", "scope.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(root, scopeSchemaJSON) {
		t.Fatal("embedded scope.v1.json differs from schemas/scope.v1.json")
	}
}
