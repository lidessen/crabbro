package quota

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestZcodeProbePaths(t *testing.T) {
	var paths []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.RequestURI())
		body := `{"code":200,"data":{"limits":[{"unit":3,"usage":100,"remaining":60}]}}`
		if r.URL.Path == "/api/biz/customer-package-reset/list" {
			body = `{"code":200,"data":{"fiveHourResets":[{"available":true}]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	q, err := Probe(context.Background(), client, Spec{Provider: "zcode", BaseURL: "https://example.test/v1"}, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "/api/monitor/usage/quota/limit" || paths[1] != "/api/biz/customer-package-reset/list?targetType=PERSONAL" || q.ResetsRemaining != 1 {
		t.Fatalf("paths = %v, resets = %d", paths, q.ResetsRemaining)
	}
}

func TestProbeProviders(t *testing.T) {
	tests := []struct {
		provider, payload, balance string
		usage                      float64
	}{
		{"deepseek", `{"balance_infos":[{"currency":"USD","total_balance":"12.5"}]}`, "USD 12.50", 0},
		{"zcode", `{"code":200,"data":{"level":"Pro","limits":[{"unit":3,"usage":100,"remaining":60}]}}`, "", 40},
		{"minimax-cn", `{"model_remains":[{"model_name":"general","current_interval_used_percent":25}]}`, "", 25},
	}
	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/biz/customer-package-reset/list" {
					if r.URL.Query().Get("targetType") != "PERSONAL" {
						t.Errorf("reset targetType = %q", r.URL.Query().Get("targetType"))
					}
					fmt.Fprint(w, `{"code":0,"data":{"fiveHourResets":[{"available":true}],"weekResets":[]}}`)
					return
				}
				if tt.provider == "zcode" && r.URL.Path != "/api/monitor/usage/quota/limit" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, tt.payload)
			}))
			defer server.Close()
			q, err := Probe(context.Background(), nil, Spec{Provider: tt.provider, BaseURL: server.URL}, "test-key")
			if err != nil {
				t.Fatal(err)
			}
			if q.Balance != tt.balance {
				t.Fatalf("balance = %q", q.Balance)
			}
			if tt.provider != "deepseek" && (q.UsagePct == nil || *q.UsagePct != tt.usage) {
				t.Fatalf("usage = %v", q.UsagePct)
			}
			if tt.provider == "zcode" && q.ResetsRemaining != 1 {
				t.Fatalf("resets = %d", q.ResetsRemaining)
			}
		})
	}
}

func TestProbeErrorsAreSanitized(t *testing.T) {
	const secret = "sensitive-test-credential"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, secret)
	}))
	defer server.Close()
	for _, provider := range []string{"zenmux", "deepseek", "minimax-cn"} {
		_, err := Probe(context.Background(), nil, Spec{Provider: provider, BaseURL: server.URL}, secret)
		if err == nil {
			t.Fatalf("%s: expected error", provider)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), server.URL) {
			t.Fatalf("%s: unsanitized error %q", provider, err)
		}
		if provider == "zenmux" && err.Error() != "zenmux key lacks management scope (HTTP 403)" {
			t.Fatalf("scope error = %q", err)
		}
	}
}

func TestResolveProvider(t *testing.T) {
	if ResolveProvider("zenmux-jev", "zenmux_key") != "" || ResolveProvider("plan", "deepseek_key") != "deepseek" {
		t.Fatal("unexpected provider resolution")
	}
}
