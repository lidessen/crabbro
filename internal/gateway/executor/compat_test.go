package executor

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/provider"
)

func TestProviderCompatIntegration(t *testing.T) {
	up := &testUpstream{server: &httptest.Server{URL: "http://example.test"}}
	exec, snap := newExecutorFixture(t, up)
	snap.Plans["plan-0"].Provider = "minimax-cn"
	body := `{"context_management":{"edits":[]},"messages":[{"role":"user","content":"hello"}],"model":"claude-0","output_config":{"effort":"high"},"thinking":{"type":"adaptive","display":"updates"},"tools":[{"name":"custom","input_schema":{"type":"object","properties":{}}},{"type":"advisor_20260301","name":"advisor"}]}`
	var upstream []byte
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		var err error
		upstream, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(anthropicOK))}, nil
	}
	rec := serveAnthropic(t, exec, snap, body)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(upstream, []byte("advisor_20260301")) {
		t.Fatalf("advisor retained: %s", upstream)
	}
	for _, want := range []string{"custom", "thinking", "updates", "output_config", "context_management"} {
		if !bytes.Contains(upstream, []byte(want)) {
			t.Fatalf("missing %s: %s", want, upstream)
		}
	}
	exec.Compat = provider.NewCompatRegistry()
	rec = serveAnthropic(t, exec, snap, body)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if string(upstream) != body {
		t.Fatalf("expected unchanged body; got %s", upstream)
	}
}
