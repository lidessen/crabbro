package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
)

func vendorFixture(t *testing.T, vendors ...string) (*Executor, *config.Snapshot) {
	t.Helper()
	var upstreams []*testUpstream
	for i := range vendors {
		upstreams = append(upstreams, &testUpstream{server: &httptest.Server{URL: fmt.Sprintf("https://origin-%d.example", i)}})
	}
	e, snap := newExecutorFixture(t, upstreams...)
	for i, vendor := range vendors {
		snap.Plans[fmt.Sprintf("plan-%d", i)].Provider = vendor
	}
	return e, snap
}

func vendorResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

const userTurn = `{"model":"coding-main","messages":[{"role":"user","content":"hello"}]}`

func TestVendorHistoryOnFailoverAndReturn(t *testing.T) {
	e, snap := vendorFixture(t, "zcode", "zcode", "vercel")
	const block = `{"type":"thinking","thinking":"private step","signature":"signed-by-a"}`
	const history = `{"model":"coding-main","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":[` + block + `,{"type":"text","text":"answer"}]},{"role":"user","content":"continue"}]}`
	var hosts []string
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		switch len(hosts) {
		case 1:
			return vendorResponse(200, strings.Replace(anthropicOK, `{"type":"text","text":"ok"}`, block+`,{"type":"text","text":"answer"}`, 1)), nil
		case 2, 4:
			if !strings.Contains(body, block) {
				t.Errorf("lost signed block on same vendor: %s", body)
			}
			if len(hosts) == 2 {
				return vendorResponse(400, `{"error":{"type":"invalid_request_error","message":"vendor rejected input"}}`), nil
			}
		case 3:
			if strings.Contains(body, "signed-by-a") || strings.Contains(body, "private step") || !strings.Contains(body, "answer") {
				t.Errorf("wrong foreign history: %s", body)
			}
		}
		return vendorResponse(200, anthropicOK), nil
	}
	for _, body := range []string{userTurn, history, history} {
		if rec := serveAnthropic(t, e, snap, body); rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
	// Skip the sibling on retry. On the next request the failed plan is
	// demoted, and the sibling can still replay its vendor's signature.
	if !slices.Equal(hosts, []string{"origin-0.example", "origin-0.example", "origin-2.example", "origin-1.example"}) {
		t.Fatalf("attempt order: %v", hosts)
	}
}

func TestVendorRetryBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		vendors    []string
		hits       int
	}{
		{"all vendors", "rejected", []string{"a", "b", "c"}, 3},
		{"same vendor", "rejected", []string{"a", "a"}, 1},
		{"empty rejection", "", []string{"", "", ""}, 3},
		{"client error", "missing required field", []string{"a", "b"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, snap := vendorFixture(t, tc.vendors...)
			hits := 0
			e.roundTrip = func(*http.Request) (*http.Response, error) {
				hits++
				return vendorResponse(400, tc.body), nil
			}
			rec := serveAnthropic(t, e, snap, userTurn)
			if hits != tc.hits || rec.Code != 400 || rec.Body.String() != tc.body {
				t.Fatalf("hits=%d status=%d body=%s", hits, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestVendorHistoryAfterRequestTransforms(t *testing.T) {
	for _, proto := range []string{config.ProtocolAnthropic, config.ProtocolOpenAIChat} {
		t.Run(proto, func(t *testing.T) {
			e, snap := vendorFixture(t, "vercel")
			snap.Routes[0].Match.Protocols = []string{proto}
			snap.Plans["plan-0"].RequestTransform.SetBodyFields = map[string]any{"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "signature": "foreign", "thinking": "hidden"}, map[string]any{"type": "text", "text": "keep"}}},
				map[string]any{"role": "user", "content": "continue"},
			}}
			e.roundTrip = func(r *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), "foreign") || strings.Contains(string(raw), "hidden") || !strings.Contains(string(raw), "keep") || int64(len(raw)) != r.ContentLength {
					t.Errorf("bad wire history %s", raw)
				}
				return vendorResponse(200, anthropicOK), nil
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(userTurn)), snap, codec.IngressInfo{Protocol: proto, Family: config.FamilyGenerative, Action: "messages", RequestedModel: "coding-main"}, []byte(userTurn))
			if rec.Code != 200 || (proto != config.ProtocolAnthropic && rec.Header().Get("X-Crabbro-Translated") != "1") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
