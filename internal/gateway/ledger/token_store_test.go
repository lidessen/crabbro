package ledger

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestTokenStoreLifecycleAndRestartPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "usage.db")
	st, err := Open(dbPath, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	secret1, prefix1, hash1, err := GenerateGatewaySecret()
	if err != nil {
		t.Fatalf("GenerateGatewaySecret: %v", err)
	}
	if !strings.HasPrefix(secret1, GatewayTokenPrefix) {
		t.Fatalf("secret missing prefix %q: %q", GatewayTokenPrefix, secret1)
	}
	if len(hash1) != 64 || hash1 == secret1 || strings.Contains(hash1, secret1) {
		t.Fatalf("unexpected hash: %q", hash1)
	}

	// Empty scope must fail least-privilege validation.
	if _, err := st.CreateToken(TokenRecord{
		ID:          "empty-scope",
		TokenPrefix: prefix1,
		TokenHash:   hash1,
		Enabled:     true,
	}); err == nil {
		t.Fatal("expected error for empty token scope")
	}

	exp := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	created, err := st.CreateToken(TokenRecord{
		ID:          "laptop",
		Description: "Work laptop",
		TokenPrefix: prefix1,
		TokenHash:   hash1,
		Enabled:     true,
		AllowPlans:  []string{"chatgpt-oauth", "chatgpt-oauth"},
		Limits: []config.TokenLimitSpec{
			{Metric: config.PolicyMetricCostUSD, Amount: 5, Window: "24h"},
		},
		ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if len(created.AllowPlans) != 1 || created.AllowPlans[0] != "chatgpt-oauth" {
		t.Fatalf("expected deduplicated AllowPlans, got %v", created.AllowPlans)
	}

	// Duplicate ID must fail with ErrTokenExists.
	_, prefix2, hash2, _ := GenerateGatewaySecret()
	if _, err := st.CreateToken(TokenRecord{
		ID:          "laptop",
		TokenPrefix: prefix2,
		TokenHash:   hash2,
		Enabled:     true,
		AllowAll:    true,
	}); !errors.Is(err, ErrTokenExists) {
		t.Fatalf("expected ErrTokenExists, got %v", err)
	}

	// Touch usage and verify UpdateToken.
	usedAt := time.Now().UTC().Truncate(time.Millisecond)
	if err := st.TouchTokenUsage("laptop", "192.168.50.10", usedAt); err != nil {
		t.Fatalf("TouchTokenUsage: %v", err)
	}
	updated, err := st.UpdateToken("laptop", func(r *TokenRecord) error {
		r.Description = "Updated laptop"
		r.AllowRoutes = []string{"worker"}
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateToken: %v", err)
	}
	if updated.Description != "Updated laptop" || len(updated.AllowRoutes) != 1 || updated.AllowRoutes[0] != "worker" {
		t.Fatalf("unexpected updated token: %+v", updated)
	}
	if updated.LastUsedAt == nil || updated.LastUsedIP != "192.168.50.10" {
		t.Fatalf("expected last_used metadata to persist, got %+v", updated)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Re-open usage.db and verify full persistence.
	st2, err := Open(dbPath, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("Re-Open: %v", err)
	}
	defer st2.Close()

	got, err := st2.GetToken("laptop")
	if err != nil {
		t.Fatalf("GetToken after reopen: %v", err)
	}
	if got.TokenHash != hash1 || got.TokenPrefix != prefix1 || got.Description != "Updated laptop" {
		t.Fatalf("reopened token mismatch: %+v", got)
	}
	if len(got.Limits) != 1 || got.Limits[0].Metric != "cost_usd" || got.Limits[0].Amount != 5 {
		t.Fatalf("reopened limits mismatch: %+v", got.Limits)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) {
		t.Fatalf("reopened expiresAt mismatch: got %v want %v", got.ExpiresAt, exp)
	}

	if err := st2.DeleteToken("laptop"); err != nil {
		t.Fatalf("DeleteToken: %v", err)
	}
	if err := st2.DeleteToken("laptop"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("expected ErrTokenNotFound on second delete, got %v", err)
	}
}
