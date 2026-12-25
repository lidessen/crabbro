package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestModelCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		path string
		run  func(context.Context, *clientConfig, []string) error
	}{
		{"find", "/v1/find", cmdFind},
		{"rules draft", "/v1/rules/draft", cmdRulesDraft},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			t.Run("slow response", func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != tc.path {
						t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, tc.path)
					}
					select {
					case <-r.Context().Done():
					case <-time.After(11 * time.Second):
						fmt.Fprintln(w, "{}")
					}
				}))
				defer srv.Close()
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://")}
				if err := tc.run(ctx, cfg, []string{"test request"}); err != nil {
					t.Fatal(err)
				}
			})

			t.Run("cancel in flight", func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Error(err)
						cancel()
						return
					}
					fmt.Fprint(w, "{")
					w.(http.Flusher).Flush()
					cancel()
					select {
					case <-r.Context().Done():
					case <-time.After(30 * time.Second):
						t.Error("server did not observe request cancellation")
					}
				}))
				defer srv.Close()
				defer cancel()
				cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://")}
				if err := tc.run(ctx, cfg, []string{"test request"}); !errors.Is(err, context.Canceled) {
					t.Fatalf("command error = %v, want context canceled", err)
				}
			})
		})
	}
}

func TestControlRequestTimeout(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(11 * time.Second):
			fmt.Fprintln(w, "{}")
		}
	}))
	defer srv.Close()
	cfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://")}
	resp, err := doRequest(cfg, http.MethodGet, "/v1/status", nil)
	if resp != nil {
		defer resp.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request error = %v, want deadline exceeded", err)
	}
}
