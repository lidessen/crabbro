package plugin

import (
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
	"time"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestHostFrames(t *testing.T) {
	bun := requireBun(t)
	dir, err := os.MkdirTemp("", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := extractRuntime(dir); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "h")
	cmd := exec.Command(bun, filepath.Join(dir, "host.mjs"), sock)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	var conn net.Conn
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := net.Dial("unix", sock)
		if err == nil {
			conn = c
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer conn.Close()
	write := func(msg map[string]any) {
		body, _ := json.Marshal(msg)
		var head [4]byte
		binary.BigEndian.PutUint32(head[:], uint32(len(body)))
		conn.Write(head[:])
		conn.Write(body)
	}
	read := func() map[string]any {
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		var n uint32
		if err := binary.Read(conn, binary.BigEndian, &n); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatal(err)
		}
		var msg map[string]any
		if err := json.Unmarshal(buf, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	write(map[string]any{"type": "hello", "id": "h"})
	if read()["type"] != "hello" {
		t.Fatal("hello")
	}
	entry, err := filepath.Abs(filepath.Join("..", "..", "testdata", "plugins", "hmac", "index.js"))
	if err != nil {
		t.Fatal(err)
	}
	write(map[string]any{"type": "activate", "id": "a", "package": "hmac", "entry": entry, "isolation": "worker", "heapMb": 64})
	msg := read()
	if msg["id"] != "a" {
		t.Fatalf("activate reply %#v", msg)
	}
	write(map[string]any{"type": "shutdown", "id": "s"})
	// The host may answer with a result or exit before the reply is read.
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	_, _ = io.Copy(io.Discard, conn)
}

func TestInstallAndSign(t *testing.T) {
	requireBun(t)
	secStore := secret.New(t.TempDir())
	m, err := NewManager(t.TempDir(), secStore)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	src := filepath.Join("..", "..", "testdata", "plugins", "hmac")
	if _, err := m.Install(src, true); err != nil {
		t.Fatal(err)
	}
	// list does not require the host.
	if st := m.Status(); st.Running {
		t.Fatal("install started the host")
	}
	if err := secStore.Set("partner", "topsecret"); err != nil {
		t.Fatal(err)
	}
	if err := m.AddInstance("hmac", "primary", nil, map[string]string{"partner_hmac": "partner"}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Invoke(context.Background(), rule.InvokeRequest{
		Plugin: "hmac", Instance: "primary", Capability: "sign", Kind: "uses",
		Payload: map[string]any{"request": map[string]any{"method": "POST", "path": "/v1/pay"}},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	header, _ := res.Outputs["header"].(string)
	if header == "" || header == "v1=" {
		t.Fatalf("header = %q outputs=%v", header, res.Outputs)
	}
	if _, err := m.Describe("hmac"); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleScriptsDoNotRun(t *testing.T) {
	requireBun(t)
	dir := t.TempDir()
	m, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	src := filepath.Join("..", "..", "testdata", "plugins", "lifecycle")
	if _, err := m.Install(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "lifecycle", "pwned")); !os.IsNotExist(err) {
		t.Fatal("preinstall ran")
	}
}

func TestMissingLock(t *testing.T) {
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "package.json"), []byte(`{"name":"x","version":"1.0.0","crabbro":{"id":"x","api":"1.0.0","entry":"index.js"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "index.js"), []byte("export default {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(src, false); err == nil {
		t.Fatal("expected missing lockfile to fail")
	}
}

func TestEnsureHostHonorsCallerContext(t *testing.T) {
	t.Run("timeout_returns_promptly", func(t *testing.T) {
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		entered := make(chan struct{})
		m.ensureBun = func(ctx context.Context) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err = m.Invoke(ctx, rule.InvokeRequest{Plugin: "missing", Instance: "local", Capability: "x"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Invoke error = %v, want context.DeadlineExceeded", err)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("Invoke took %v to cancel", took)
		}
		select {
		case <-entered:
		default:
			t.Fatal("ensureBun was never entered")
		}
	})

	t.Run("close_does_not_deadlock", func(t *testing.T) {
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		m.ensureBun = func(ctx context.Context) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}

		invokeDone := make(chan error, 1)
		go func() {
			_, err := m.Invoke(context.Background(), rule.InvokeRequest{Plugin: "missing", Instance: "local", Capability: "x"})
			invokeDone <- err
		}()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("ensureBun was not entered in time")
		}

		closeDone := make(chan struct{})
		go func() {
			m.Close()
			close(closeDone)
		}()
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("Close() deadlocked while Invoke was blocked in ensureBun")
		}
		select {
		case err := <-invokeDone:
			if err == nil {
				t.Fatal("blocked Invoke returned nil after Close()")
			}
		case <-time.After(time.Second):
			t.Fatal("blocked Invoke did not return after Close()")
		}
	})
}

// Multiple concurrent Invoke calls against a cold Manager must all succeed
// without writing activate/invoke frames before the hello handshake completes.
func TestConcurrentColdStartInvoke(t *testing.T) {
	m := managerWith(t)
	const n = 10
	start := make(chan struct{})
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			_, err := invoke(m, "ok", 5*time.Second)
			errs <- err
		}()
	}
	close(start)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent cold-start Invoke %d failed: %v", i, err)
		}
	}
}
