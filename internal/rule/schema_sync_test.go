package rule

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedSchemaMatchesTopLevel(t *testing.T) {
	root, err := os.ReadFile(filepath.Join("..", "..", "schemas", "rule.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(root, ruleSchemaJSON) {
		t.Fatal("embedded rule.v1.json differs from schemas/rule.v1.json")
	}
}
