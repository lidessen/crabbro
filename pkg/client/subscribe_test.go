package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func awaitSubscribeError(t *testing.T, c *Client) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	events, errs, err := c.Subscribe(ctx, EventFilter{})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-events:
			if ok {
				continue
			}
			select {
			case streamErr, ok := <-errs:
				if !ok {
					return nil
				}
				return streamErr
			case <-deadline:
				t.Fatal("timed out waiting for terminal error after events closed")
				return nil
			}
		case <-deadline:
			t.Fatal("timed out waiting for events channel to close")
			return nil
		}
	}
}

func TestSubscribePropagatesRejectedStatuses(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"code":"REJECTED","message":"stream rejected"}}`)
			}))
			defer srv.Close()
			err := awaitSubscribeError(t, New(Options{BaseURL: srv.URL}))
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
				t.Fatalf("terminal error = %v, want APIError status %d", err, status)
			}
			if apiErr.Message != "stream rejected" {
				t.Fatalf("APIError message = %q", apiErr.Message)
			}
		})
	}
}

func TestSubscribePropagatesInitialTransportError(t *testing.T) {
	sentinel := errors.New("dial refused")
	c := New(Options{BaseURL: "http://daemon.invalid", Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, sentinel
	})})
	err := awaitSubscribeError(t, c)
	if !errors.Is(err, sentinel) {
		t.Fatalf("terminal error = %v, want %v", err, sentinel)
	}
}

type brokenStreamBody struct {
	sent bool
	err  error
}

func (b *brokenStreamBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		data := []byte("id: 1\ndata: {\"id\":1,\"type\":\"request_started\"}\n\n")
		n := copy(p, data)
		return n, nil
	}
	return 0, b.err
}

func (b *brokenStreamBody) Close() error { return nil }

func TestSubscribePropagatesStreamReadError(t *testing.T) {
	sentinel := errors.New("stream reset")
	var requests atomic.Int32
	c := New(Options{BaseURL: "http://daemon.invalid", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &brokenStreamBody{err: sentinel},
			Request:    r,
		}, nil
	})})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	events, errs, err := c.Subscribe(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	gotEvent := false
	for ev := range events {
		if ev.ID == 1 {
			gotEvent = true
		}
	}
	if !gotEvent {
		t.Fatal("expected the complete event before the stream error")
	}
	if streamErr := <-errs; !errors.Is(streamErr, sentinel) {
		t.Fatalf("terminal error = %v, want %v", streamErr, sentinel)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("stream errors must not reconnect; requests = %d", got)
	}
}

func TestSubscribeCleanEOFResumes(t *testing.T) {
	var requests atomic.Int32
	c := New(Options{BaseURL: "http://daemon.invalid", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(&cleanEOFBody{}),
			Request:    r,
		}, nil
	})})
	ctx, cancel := context.WithCancel(context.Background())
	events, errs, err := c.Subscribe(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for requests.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	for range events {
	}
	if streamErr, ok := <-errs; ok && streamErr != nil {
		t.Fatalf("context cancellation must not report an error: %v", streamErr)
	}
	if got := requests.Load(); got < 2 {
		t.Fatalf("clean EOF did not trigger a resume request; requests = %d", got)
	}
}

type cleanEOFBody struct{}

func (c *cleanEOFBody) Read([]byte) (int, error) { return 0, io.EOF }
func (c *cleanEOFBody) Close() error             { return nil }
