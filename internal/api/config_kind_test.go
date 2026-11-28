package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/rule"
)

func TestConfigRejectsInvalidKindBeforeRuleStore(t *testing.T) {
	handlers := map[string]func(*Server, http.ResponseWriter, *http.Request){
		"draft":    (*Server).handleConfigDraft,
		"validate": (*Server).handleConfigValidate,
		"commit":   (*Server).handleConfigCommit,
		"discard":  (*Server).handleConfigDiscard,
	}
	for name, handler := range handlers {
		for _, tc := range []struct {
			kind   string
			status int
		}{{"unknown", http.StatusBadRequest}, {"scope", http.StatusServiceUnavailable}} {
			t.Run(name+"/"+tc.kind, func(t *testing.T) {
				dir := t.TempDir()
				draft := filepath.Join(dir, "allow.yaml.draft")
				original := []byte("sentinel draft")
				if err := os.WriteFile(draft, original, 0600); err != nil {
					t.Fatal(err)
				}
				s := &Server{RulesDir: rule.OpenDir(dir)}
				req := httptest.NewRequest(http.MethodPost, "/?id=allow&kind="+tc.kind, strings.NewReader("replacement"))
				rec := httptest.NewRecorder()
				handler(s, rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
				}
				got, err := os.ReadFile(draft)
				if err != nil || string(got) != string(original) {
					t.Fatalf("rule draft changed: %q, %v", got, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "allow.yaml")); !os.IsNotExist(err) {
					t.Fatalf("rule live file touched: %v", err)
				}
			})
		}
	}
}
