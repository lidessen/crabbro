package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayUsagePrettyRetries(t *testing.T) {
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/usage": func(w http.ResponseWriter, r *http.Request) {
			writeStatus(w, api.GatewayUsageResponse{
				Window: "24h", Totals: api.GatewayUsageBucket{Requests: 3, Errors: 1, Retries: 2, AvgTokensPerSec: 42.5, AvgDurationMs: 300},
				Buckets: []api.GatewayUsageBucket{
					{Plan: "a", Model: "one", Requests: 2, Retries: 2, AvgTokensPerSec: 42.5},
					{Plan: "b", Model: "two", Requests: 1},
				},
			})
		},
	})
	defer server.Close()
	out := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"usage", "--pretty"}); err != nil {
			t.Errorf("gateway usage: %v", err)
		}
	})
	for _, want := range []string{
		"WINDOW\tSCOPE\tPLAN\tMODEL\tCLIENT\tREQUESTS\tERRORS\tRETRIES\tTOKENS\tCACHE HIT\tAVG TTFT\tAVG DURATION\tTOK/SEC",
		"24h\ttotal\t-\t-\t-\t3\t1\t2\t0\t0%\t0ms\t300ms\t42.5",
		"24h\tbucket\ta\tone\t-\t2\t0\t2\t0\t0%\t0ms\t0ms\t42.5",
		"24h\tbucket\tb\ttwo\t-\t1\t0\t0\t0\t0%\t0ms\t0ms\t—",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Fatalf("usage output contains ANSI escapes: %q", out)
	}
}
