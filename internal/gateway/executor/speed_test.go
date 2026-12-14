package executor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

func TestBackgroundHeaderRoutesAndStaysLocal(t *testing.T) {
	up := &testUpstream{server: &httptest.Server{URL: "https://upstream.example"}}
	e, snap := newExecutorFixture(t, up, up)
	snap.Routes[0].Policy.Preset = config.PresetBalanced
	for i, ms := range []int64{1000, 10000} {
		e.health().RecordAttempt(fmt.Sprintf("plan-%d", i), fmt.Sprintf("claude-%d", i), router.AttemptMetrics{OutputTokens: 100, GenMs: ms}, time.Now())
	}
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		if r.Header.Get(router.UrgencyHeader) != "" {
			t.Error("urgency leaked upstream")
		}
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicOK)
		return w.Result(), nil
	}
	const body = `{"model":"coding-main","messages":[]}`
	for header, want := range map[string]string{" Background ": "claude-1", "unknown": "claude-0"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		req.Header.Set(router.UrgencyHeader, header)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req, snap, codec.IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, RequestedModel: "coding-main"}, []byte(body))
		if rec.Code != 200 || rec.Header().Get("X-Crabbro-Model") != want {
			t.Fatalf("status %d, model %q", rec.Code, rec.Header().Get("X-Crabbro-Model"))
		}
	}
}
