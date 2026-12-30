package siwc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoverCachesValidMetadata(t *testing.T) {
	var calls atomic.Int32
	base, hc := testServer(t, func(base string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			_ = json.NewEncoder(w).Encode(metadata(base))
		})
	})
	c := Client{Issuer: base, HTTPClient: hc}
	want := metadata(base)
	for i := 0; i < 3; i++ {
		got, err := c.Discover(context.Background())
		if err != nil || got != want {
			t.Fatalf("Discover #%d = %+v, %v; want %+v", i, got, err, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("discovery endpoint called %d times, want 1", calls.Load())
	}
}

func TestDiscoverRefreshesExpiredCache(t *testing.T) {
	var calls atomic.Int32
	base, hc := testServer(t, func(base string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			d := metadata(base)
			if calls.Add(1) > 1 {
				d.TokenEndpoint = base + "/token-v2"
			}
			_ = json.NewEncoder(w).Encode(d)
		})
	})
	c := Client{Issuer: base, HTTPClient: hc}
	first, err := c.Discover(context.Background())
	if err != nil || first.TokenEndpoint != base+"/token" {
		t.Fatalf("first Discover = %+v, %v", first, err)
	}
	key := discoveryCacheKey{issuer: base, client: hc}
	discoveryCache.Lock()
	entry, ok := discoveryCache.entries[key]
	if !ok {
		discoveryCache.Unlock()
		t.Fatal("discovery metadata was not cached")
	}
	entry.until = time.Now().Add(-time.Second)
	discoveryCache.entries[key] = entry
	discoveryCache.Unlock()

	refreshed, err := c.Discover(context.Background())
	if err != nil || refreshed.TokenEndpoint != base+"/token-v2" {
		t.Fatalf("refreshed Discover = %+v, %v", refreshed, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("discovery endpoint called %d times, want 2", calls.Load())
	}
}

func TestDiscoverDoesNotCacheFailures(t *testing.T) {
	for name, fail := range map[string]func(http.ResponseWriter, string){
		"http error": func(w http.ResponseWriter, _ string) {
			http.Error(w, "unavailable", http.StatusInternalServerError)
		},
		"invalid metadata": func(w http.ResponseWriter, base string) {
			d := metadata(base)
			d.TokenEndpoint = "https://attacker.example/token"
			_ = json.NewEncoder(w).Encode(d)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			base, hc := testServer(t, func(base string) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if calls.Add(1) == 1 {
						fail(w, base)
						return
					}
					_ = json.NewEncoder(w).Encode(metadata(base))
				})
			})
			c := Client{Issuer: base, HTTPClient: hc}
			if _, err := c.Discover(context.Background()); err == nil {
				t.Fatal("first Discover accepted a failure")
			}
			got, err := c.Discover(context.Background())
			if err != nil || got != metadata(base) {
				t.Fatalf("Discover after failure = %+v, %v", got, err)
			}
			if calls.Load() != 2 {
				t.Fatalf("discovery endpoint called %d times, want 2", calls.Load())
			}
			if _, err := c.Discover(context.Background()); err != nil || calls.Load() != 2 {
				t.Fatalf("successful discovery was not cached: err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestDiscoverCacheIsolatesIssuerAndClient(t *testing.T) {
	t.Run("issuer", func(t *testing.T) {
		var mu sync.Mutex
		calls := map[string]int{}
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			base := r.URL.Scheme + "://" + r.URL.Host
			mu.Lock()
			calls[base]++
			mu.Unlock()
			raw, _ := json.Marshal(metadata(base))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(string(raw))),
			}, nil
		})}
		issuers := []string{"http://127.0.0.1:21001", "http://127.0.0.1:21002"}
		for _, issuer := range issuers {
			c := Client{Issuer: issuer, HTTPClient: hc}
			for i := 0; i < 2; i++ {
				got, err := c.Discover(context.Background())
				if err != nil || got.Issuer != issuer {
					t.Fatalf("Discover(%s) = %+v, %v", issuer, got, err)
				}
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, issuer := range issuers {
			if calls[issuer] != 1 {
				t.Fatalf("issuer %s fetched %d times, want 1", issuer, calls[issuer])
			}
		}
	})

	t.Run("client", func(t *testing.T) {
		const issuer = "https://issuer.example"
		var callsA, callsB atomic.Int32
		newClient := func(calls *atomic.Int32, tokenSuffix string) *http.Client {
			return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				d := Discovery{
					Issuer:                issuer,
					AuthorizationEndpoint: issuer + "/authorize",
					TokenEndpoint:         issuer + tokenSuffix,
					JWKSURI:               issuer + "/jwks",
				}
				raw, _ := json.Marshal(d)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(raw))),
				}, nil
			})}
		}
		cA := Client{Issuer: issuer, HTTPClient: newClient(&callsA, "/token-a")}
		cB := Client{Issuer: issuer, HTTPClient: newClient(&callsB, "/token-b")}
		for _, c := range []Client{cA, cB, cA, cB} {
			if _, err := c.Discover(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		gotA, err := cA.Discover(context.Background())
		if err != nil || gotA.TokenEndpoint != issuer+"/token-a" {
			t.Fatalf("client A Discover = %+v, %v", gotA, err)
		}
		gotB, err := cB.Discover(context.Background())
		if err != nil || gotB.TokenEndpoint != issuer+"/token-b" {
			t.Fatalf("client B Discover = %+v, %v", gotB, err)
		}
		if callsA.Load() != 1 || callsB.Load() != 1 {
			t.Fatalf("client discovery calls = %d, %d; want 1, 1", callsA.Load(), callsB.Load())
		}
	})
}

func TestDiscoverConcurrentSafety(t *testing.T) {
	var calls atomic.Int32
	base, hc := testServer(t, func(base string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			time.Sleep(5 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(metadata(base))
		})
	})
	c := Client{Issuer: base, HTTPClient: hc}
	want := metadata(base)
	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	results := make(chan Discovery, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.Discover(context.Background())
			if err != nil {
				errs <- err
				return
			}
			results <- got
		}()
	}
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatalf("concurrent Discover: %v", err)
	}
	for got := range results {
		if got != want {
			t.Fatalf("concurrent Discover = %+v, want %+v", got, want)
		}
	}
	warm := calls.Load()
	if warm < 1 || warm > workers {
		t.Fatalf("discovery endpoint called %d times, want 1..%d", warm, workers)
	}
	if _, err := c.Discover(context.Background()); err != nil || calls.Load() != warm {
		t.Fatalf("cache miss after concurrent warmup: err=%v calls=%d->%d", err, warm, calls.Load())
	}
}
