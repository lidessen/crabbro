package inproc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPipeResponseBuffered(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	resp, err := PipeResponse(req, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "original")
		w.WriteHeader(http.StatusCreated)
		w.Header().Set("X-Test", "changed")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "body")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "body" || resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Test") != "original" {
		t.Fatalf("response: status=%d header=%v body=%q err=%v", resp.StatusCode, resp.Header, body, err)
	}
}

func TestPipeResponseStreamingAndClose(t *testing.T) {
	done := make(chan error, 1)
	resp, err := PipeResponse(httptest.NewRequest(http.MethodGet, "/", nil), func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		_, err := io.WriteString(w, "first")
		if err == nil {
			_, err = io.WriteString(w, "second")
		}
		done <- err
	})
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, b); err != nil || string(b) != "first" {
		t.Fatalf("first chunk %q: %v", b, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write after close: %v", err)
	}
}

func TestPipeResponseCancellation(t *testing.T) {
	t.Run("pre-canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		called := false
		_, err := PipeResponse(httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx), func(http.ResponseWriter, *http.Request) { called = true })
		if err == nil || called {
			t.Fatalf("err=%v called=%v", err, called)
		}
	})
	t.Run("mid-stream", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		resp, err := PipeResponse(httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx), func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			<-ctx.Done()
			_, err := io.WriteString(w, "data")
			done <- err
		})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("write: %v", err)
		}
		if _, err := io.ReadAll(resp.Body); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("read: %v", err)
		}
	})
}

func TestPipeResponsePanic(t *testing.T) {
	t.Run("before commit", func(t *testing.T) {
		_, err := PipeResponse(httptest.NewRequest(http.MethodGet, "/", nil), func(http.ResponseWriter, *http.Request) { panic("failure") })
		if err == nil || !strings.Contains(err.Error(), "gateway handler failed") {
			t.Fatalf("error: %v", err)
		}
	})
	t.Run("after commit", func(t *testing.T) {
		resp, err := PipeResponse(httptest.NewRequest(http.MethodGet, "/", nil), func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush(); panic("failure") })
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if err == nil || !strings.Contains(err.Error(), "gateway handler failed") {
			t.Fatalf("error: %v", err)
		}
	})
}
