package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestParseTokenLimitSpecs(t *testing.T) {
	cases := []struct {
		in     string
		metric string
		amount float64
		window string
		mode   string
		action string
	}{
		{"$5/24h", "cost_usd", 5, "24h", "", ""},
		{"2.5usd/7d", "cost_usd", 2.5, "7d", "", ""},
		{"100req/1h", "requests", 100, "1h", "", ""},
		{"500ktok/24h", "tokens", 500_000, "24h", "", ""},
		{"1.5mtok/7d", "tokens", 1_500_000, "7d", "", ""},
		{"cost_usd:10:24h:fixed:warn", "cost_usd", 10, "24h", "fixed", "warn"},
	}
	for _, tc := range cases {
		got, err := parseTokenLimitSpecs([]string{tc.in})
		if err != nil {
			t.Fatalf("parseTokenLimitSpecs(%q): %v", tc.in, err)
		}
		if len(got) != 1 || got[0].Metric != tc.metric || got[0].Amount != tc.amount ||
			got[0].Window != tc.window || got[0].WindowMode != tc.mode || got[0].Action != tc.action {
			t.Fatalf("parseTokenLimitSpecs(%q) = %+v, want metric=%s amount=%v window=%s mode=%s action=%s",
				tc.in, got, tc.metric, tc.amount, tc.window, tc.mode, tc.action)
		}
	}
}

func TestGatewayTokenCLICommands(t *testing.T) {
	now := time.Now().UTC()
	var lastCreate shared.GatewayTokenCreateRequest
	var lastToggle shared.GatewayTokenToggleRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/gateway/tokens":
			_ = json.NewDecoder(r.Body).Decode(&lastCreate)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(shared.GatewayTokenSecretResponse{
				Token: shared.GatewayTokenSummary{
					ID:         lastCreate.ID,
					Prefix:     "cb_gw_12345678",
					Enabled:    true,
					AllowPlans: lastCreate.AllowPlans,
					Limits:     lastCreate.Limits,
					CreatedAt:  now,
					UpdatedAt:  now,
				},
				Secret: "cb_gw_1234567890abcdef",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/gateway/tokens":
			_ = json.NewEncoder(w).Encode(shared.GatewayTokenListResponse{
				Tokens: []shared.GatewayTokenSummary{{
					ID:         "phone",
					Prefix:     "cb_gw_12345678",
					Enabled:    true,
					AllowPlans: []string{"chatgpt-oauth"},
					CreatedAt:  now,
					UpdatedAt:  now,
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/gateway/tokens/phone/toggle":
			_ = json.NewDecoder(r.Body).Decode(&lastToggle)
			_ = json.NewEncoder(w).Encode(shared.GatewayTokenSummary{
				ID:      "phone",
				Prefix:  "cb_gw_12345678",
				Enabled: lastToggle.Enabled,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/gateway/tokens/phone":
			_ = json.NewEncoder(w).Encode(shared.GatewayTokenSummary{ID: "phone", Prefix: "cb_gw_12345678", Enabled: true})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/gateway/tokens/phone":
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true, "id": "phone"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://"), Token: "t", Pretty: true}

	// Create with positional ID BEFORE flags
	var buf bytes.Buffer
	if err := gatewayTokensCmdTo(cfg, []string{"create", "phone", "--plans", "chatgpt-oauth", "--limit", "$5/24h"}, &buf); err != nil {
		t.Fatalf("create: %v", err)
	}
	if lastCreate.ID != "phone" || len(lastCreate.AllowPlans) != 1 || lastCreate.AllowPlans[0] != "chatgpt-oauth" {
		t.Fatalf("unexpected create payload: %+v", lastCreate)
	}
	if !strings.Contains(buf.String(), "cb_gw_1234567890abcdef") {
		t.Fatalf("expected secret in create output, got:\n%s", buf.String())
	}

	// Reject empty scope without --all
	buf.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"create", "bad"}, &buf); err == nil {
		t.Fatal("expected error when neither --plans, --routes, nor --all is given")
	}

	// List
	buf.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"list"}, &buf); err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(buf.String(), "phone") || !strings.Contains(buf.String(), "plans:chatgpt-oauth") {
		t.Fatalf("unexpected list output:\n%s", buf.String())
	}

	// Disable + Revoke
	buf.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"disable", "phone"}, &buf); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if lastToggle.Enabled {
		t.Fatal("expected Enabled=false on disable")
	}
	buf.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"revoke", "phone", "--yes"}, &buf); err != nil {
		t.Fatalf("revoke: %v", err)
	}
}
