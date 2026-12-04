package rule

import (
	"github.com/lidessen/crabbro/internal/shared"
	"testing"
)

func TestSyncManagedRules(t *testing.T) {
	s := NewRuleStore()
	s.rules["api"] = &shared.Rule{ID: "api"}
	s.rules["file"] = &shared.Rule{ID: "file", Source: "file"}
	for _, source := range []string{"", "file"} {
		if s.SyncManagedRules(source, nil) == nil {
			t.Fatalf("accepted source %q", source)
		}
	}
	r := &shared.Rule{ID: "managed", Name: "first", Enabled: true}
	if err := s.SyncManagedRules("gateway-plan", []*shared.Rule{r}); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Get("managed")
	gen, _ := s.Snapshot()
	if first.Version != 1 || first.Source != "gateway-plan" {
		t.Fatalf("initial rule: %+v", first)
	}
	if err := s.SyncManagedRules("gateway-plan", []*shared.Rule{r}); err != nil {
		t.Fatal(err)
	}
	next, _ := s.Get("managed")
	gen2, _ := s.Snapshot()
	if next.Version != 1 || gen2 != gen || !next.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatal("idempotent sync changed rule")
	}
	r.Name = "second"
	if err := s.SyncManagedRules("gateway-plan", []*shared.Rule{r}); err != nil {
		t.Fatal(err)
	}
	updated, _ := s.Get("managed")
	if updated.Version != 2 || !updated.CreatedAt.Equal(first.CreatedAt) {
		t.Fatal("update did not preserve creation time or increment version")
	}
	if err := s.SyncManagedRules("gateway-plan", []*shared.Rule{{ID: "file"}}); err == nil {
		t.Fatal("accepted collision")
	}
	if err := s.SyncManagedRules("gateway-plan", nil); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 2 {
		t.Fatal("removed unrelated rules")
	}
}
