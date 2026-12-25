package plugin

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lidessen/crabbro/internal/decision"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/rule"
)

type fakeDecisionInvoker struct {
	invoke func(ctx context.Context, routeID string, req *ir.DecisionRequest) (*ir.DecisionResponse, error)
}

func (f fakeDecisionInvoker) InvokeDecision(ctx context.Context, routeID string, req *ir.DecisionRequest) (*ir.DecisionResponse, error) {
	return f.invoke(ctx, routeID, req)
}

func (f fakeDecisionInvoker) DecisionStatus(string) (bool, string, string, string) {
	return true, "mock", "mock-decision", "decision"
}

func writeTestFrame(conn net.Conn, msg map[string]any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	frame := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	copy(frame[4:], body)
	_, err = conn.Write(frame)
	return err
}

func readTestFrame(r *bufio.Reader) (map[string]any, error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	var msg map[string]any
	if err := json.Unmarshal(buf, &msg); err != nil {
		return nil, err
	}
	return msg, nil
}

func newPipedManager(t *testing.T, inv decision.Invoker) (*Manager, net.Conn) {
	t.Helper()
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Decision = decision.New(inv, "decision")
	clientConn, serverConn := net.Pipe()
	m.conn = clientConn
	go m.readLoop(clientConn, m.pending)
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return m, serverConn
}

func TestDecisionBrokerAllowsOver10sWithOuterBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			outerBudget = 30 * time.Second
			decisionDur = 12 * time.Second
		)
		var sawDeadline time.Time
		inv := fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			sawDeadline, _ = ctx.Deadline()
			timer := time.NewTimer(decisionDur)
			defer timer.Stop()
			select {
			case <-timer.C:
				v := 0.8
				return &ir.DecisionResponse{
					Answers: map[string]ir.DecisionAnswer{"answer": {Noul: &v}},
					Model:   "mock-decision",
				}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		m, hostConn := newPipedManager(t, inv)
		r := bufio.NewReader(hostConn)

		start := time.Now()
		callErr := make(chan error, 1)
		go func() {
			_, err := m.roundTrip(context.Background(), map[string]any{"type": "uses", "package": "dec"}, outerBudget)
			callErr <- err
		}()

		req, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		callID, _ := req["id"].(string)
		if err := writeTestFrame(hostConn, map[string]any{
			"type":    "broker",
			"id":      "b1",
			"callId":  callID,
			"package": "dec",
			"op":      "decision.ask",
			"payload": map[string]any{"prompt": "is ok?", "type": "noul"},
		}); err != nil {
			t.Fatal(err)
		}

		res, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		if res["type"] != "brokerResult" || res["error"] != nil {
			t.Fatalf("unexpected brokerResult: %#v", res)
		}
		payload, _ := res["payload"].(map[string]any)
		if got, _ := payload["noul"].(float64); got != 0.8 {
			t.Fatalf("noul = %v, want 0.8", payload["noul"])
		}
		if want := start.Add(outerBudget); sawDeadline.Before(want.Add(-time.Second)) {
			t.Fatalf("decision deadline = %v, want near %v (outer budget)", sawDeadline, want)
		}
		if got := time.Since(start); got < decisionDur {
			t.Fatalf("elapsed = %v, want >= %v", got, decisionDur)
		}

		if err := writeTestFrame(hostConn, map[string]any{"type": "result", "id": callID, "result": map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		if err := <-callErr; err != nil {
			t.Fatalf("roundTrip error: %v", err)
		}
	})
}

func TestDecisionBrokerCancelPropagates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		invErr := make(chan error, 1)
		inv := fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			close(started)
			<-ctx.Done()
			invErr <- ctx.Err()
			return nil, ctx.Err()
		}}
		m, hostConn := newPipedManager(t, inv)
		r := bufio.NewReader(hostConn)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		callErr := make(chan error, 1)
		go func() {
			_, err := m.roundTrip(ctx, map[string]any{"type": "uses", "package": "dec"}, 30*time.Second)
			callErr <- err
		}()

		req, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		callID, _ := req["id"].(string)
		if err := writeTestFrame(hostConn, map[string]any{
			"type":    "broker",
			"id":      "b1",
			"callId":  callID,
			"package": "dec",
			"op":      "decision.ask",
			"payload": map[string]any{"prompt": "wait", "type": "noul"},
		}); err != nil {
			t.Fatal(err)
		}

		<-started
		cancelAt := time.Now()
		cancel()

		if err := <-invErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("decision ctx err = %v, want context.Canceled", err)
		}
		if got := time.Since(cancelAt); got != 0 {
			t.Fatalf("cancel took %v, want immediate", got)
		}
		if err := <-callErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("roundTrip err = %v, want context.Canceled", err)
		}
		res, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		if res["error"] == nil {
			t.Fatalf("expected brokerResult error after cancel, got %#v", res)
		}
	})
}

func TestDecisionBrokerTimeoutPropagates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ruleBudget = 500 * time.Millisecond
		started := make(chan struct{})
		invErr := make(chan error, 1)
		inv := fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			close(started)
			<-ctx.Done()
			invErr <- ctx.Err()
			return nil, ctx.Err()
		}}
		m, hostConn := newPipedManager(t, inv)
		r := bufio.NewReader(hostConn)

		start := time.Now()
		callErr := make(chan error, 1)
		go func() {
			_, err := m.roundTrip(context.Background(), map[string]any{"type": "uses", "package": "dec"}, ruleBudget)
			callErr <- err
		}()

		req, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		callID, _ := req["id"].(string)
		if err := writeTestFrame(hostConn, map[string]any{
			"type":    "broker",
			"id":      "b1",
			"callId":  callID,
			"package": "dec",
			"op":      "decision.ask",
			"payload": map[string]any{"prompt": "slow", "type": "noul"},
		}); err != nil {
			t.Fatal(err)
		}

		<-started
		if err := <-invErr; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("decision ctx err = %v, want context.DeadlineExceeded", err)
		}
		if got := time.Since(start); got != ruleBudget {
			t.Fatalf("decision ended at %v, want %v", got, ruleBudget)
		}
		if err := <-callErr; err == nil {
			t.Fatal("expected roundTrip timeout error")
		}
		res, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		if res["error"] == nil {
			t.Fatalf("expected brokerResult error after timeout, got %#v", res)
		}
	})
}

func TestDecisionBrokerRejectsMissingOrMismatchedCallID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		called := 0
		inv := fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			called++
			return nil, errors.New("should not be called")
		}}
		m, hostConn := newPipedManager(t, inv)
		r := bufio.NewReader(hostConn)

		callErr := make(chan error, 1)
		go func() {
			_, err := m.roundTrip(context.Background(), map[string]any{"type": "uses", "package": "pkg-a"}, 5*time.Second)
			callErr <- err
		}()
		req, err := readTestFrame(r)
		if err != nil {
			t.Fatal(err)
		}
		callID, _ := req["id"].(string)

		cases := []struct {
			name   string
			pkg    string
			callID string
		}{
			{name: "missing", pkg: "pkg-a", callID: ""},
			{name: "unknown", pkg: "pkg-a", callID: "does-not-exist"},
			{name: "wrong_pkg", pkg: "pkg-b", callID: callID},
		}
		for _, tc := range cases {
			frame := map[string]any{
				"type":    "broker",
				"id":      tc.name,
				"package": tc.pkg,
				"op":      "decision.ask",
				"payload": map[string]any{"prompt": "hi", "type": "noul"},
			}
			if tc.callID != "" {
				frame["callId"] = tc.callID
			}
			if err := writeTestFrame(hostConn, frame); err != nil {
				t.Fatal(err)
			}
			res, err := readTestFrame(r)
			if err != nil {
				t.Fatal(err)
			}
			if res["error"] != "broker failed" {
				t.Fatalf("%s: expected broker failed, got %#v", tc.name, res)
			}
		}

		if called != 0 {
			t.Fatalf("InvokeDecision called %d times, want 0", called)
		}
		if err := writeTestFrame(hostConn, map[string]any{"type": "result", "id": callID, "result": map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		if err := <-callErr; err != nil {
			t.Fatalf("roundTrip error: %v", err)
		}
	})
}

func TestDecisionBrokerEndToEndNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	pkgDir := t.TempDir()
	entry := `export default {
  uses: {
    ask: {
      execute: async (ctx) => {
        const res = await ctx.decision.ask({ prompt: "check", type: "noul" });
        return { match: true, outputs: { noul: res.noul } };
      },
    },
  },
};
`
	if err := os.WriteFile(filepath.Join(pkgDir, "index.js"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.state.Packages = []PackageRecord{{ID: "dec", Path: pkgDir, Entry: "index.js", Isolation: "worker", Enabled: true}}
	m.state.Instances = []InstanceRecord{{Plugin: "dec", Name: "local", Enabled: true}}

	t.Run("inherits_outer_deadline", func(t *testing.T) {
		var remaining time.Duration
		m.Decision = decision.New(fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			dl, ok := ctx.Deadline()
			if !ok {
				return nil, errors.New("missing deadline")
			}
			remaining = time.Until(dl)
			v := 0.9
			return &ir.DecisionResponse{
				Answers: map[string]ir.DecisionAnswer{"answer": {Noul: &v}},
				Model:   "mock-decision",
			}, nil
		}}, "decision")

		res, err := m.Invoke(context.Background(), rule.InvokeRequest{
			Plugin: "dec", Instance: "local", Capability: "ask", Kind: "uses", Timeout: 20 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := res.Outputs["noul"].(float64); got != 0.9 {
			t.Fatalf("noul = %v, want 0.9", res.Outputs["noul"])
		}
		if remaining <= 10*time.Second {
			t.Fatalf("decision remaining deadline = %v, want > 10s", remaining)
		}
	})

	t.Run("outer_cancel_stops_decision", func(t *testing.T) {
		started := make(chan struct{})
		invErr := make(chan error, 1)
		m.Decision = decision.New(fakeDecisionInvoker{invoke: func(ctx context.Context, _ string, _ *ir.DecisionRequest) (*ir.DecisionResponse, error) {
			close(started)
			<-ctx.Done()
			invErr <- ctx.Err()
			return nil, ctx.Err()
		}}, "decision")

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := m.Invoke(ctx, rule.InvokeRequest{
				Plugin: "dec", Instance: "local", Capability: "ask", Kind: "uses", Timeout: 20 * time.Second,
			})
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("decision was not called")
		}
		cancel()
		select {
		case err := <-invErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("decision ctx err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("decision did not observe cancellation")
		}
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("invoke err = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("invoke did not return after cancel")
		}
	})
}
