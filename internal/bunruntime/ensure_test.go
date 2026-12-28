package bunruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnsureInstallIdempotentAndCleansStaleFiles(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-test"
	zipData, sha := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)
	srv := newArchiveServer(t, map[string][]byte{archivePath: zipData})
	root := filepath.Join(t.TempDir(), "bun")
	if err := os.MkdirAll(filepath.Join(root, "versions", "old"), 0o700); err != nil {
		t.Fatal(err)
	}
	staleFiles := []string{
		filepath.Join(root, ".crabbro-bun-download-111111.part"),
		filepath.Join(root, ".crabbro-bun-state-222222.tmp"),
		filepath.Join(root, "versions", "old", ".crabbro-bun-stage-333333.part"),
		filepath.Join(root, "versions", "old", ".crabbro-bun-state-444444.tmp"),
	}
	unrelatedFiles := []string{
		filepath.Join(root, "foo.part"),
		filepath.Join(root, "bar.tmp"),
		filepath.Join(root, ".crabbro-bun-notes.tmp"),
		filepath.Join(root, "versions", "old", "foo.part"),
		filepath.Join(root, "versions", "old", "bar.tmp"),
	}
	for _, file := range append(append([]string{}, staleFiles...), unrelatedFiles...) {
		if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	got, err := m.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	want := expectedInstallPath(root, version, sha, target)
	if got != want {
		t.Fatalf("Ensure path = %q, want %q", got, want)
	}
	if srv.Hits(archivePath) != 1 {
		t.Fatalf("download hits = %d, want 1", srv.Hits(archivePath))
	}
	info, err := os.Stat(got)
	if err != nil {
		t.Fatalf("stat installed Bun: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("installed Bun mode = %o, want 755", info.Mode().Perm())
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(fakeBunScript(version, false)) {
		t.Fatal("installed binary does not match archive payload")
	}
	out, err := exec.Command(got, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != version {
		t.Fatalf("installed Bun --version = %q, %v", out, err)
	}
	for _, stale := range staleFiles {
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatalf("stale file %s was not removed: %v", stale, err)
		}
	}
	for _, unrelated := range unrelatedFiles {
		if _, err := os.Stat(unrelated); err != nil {
			t.Fatalf("unrelated file %s was removed: %v", unrelated, err)
		}
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("leftover temp files after Ensure: %v", leftovers)
	}
	if _, err := os.Stat(stateFile(root)); err != nil {
		t.Fatalf("current.json missing: %v", err)
	}

	state, err := m.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if state.Current == nil || state.Current.Version != version || state.Current.Target != target.Target ||
		state.Current.Path != got || state.Current.SHA256 != sha {
		t.Fatalf("unexpected current state: %+v", state.Current)
	}
	if state.Previous != nil {
		t.Fatalf("unexpected previous state: %+v", state.Previous)
	}
	if state.LastError != "" {
		t.Fatalf("unexpected LastError: %q", state.LastError)
	}
	if state.UpdatedAt.IsZero() || state.Current.VerifiedAt.IsZero() {
		t.Fatalf("timestamps must be recorded: %+v", state)
	}
	verifiedAt := state.Current.VerifiedAt

	again, err := m.Ensure(context.Background())
	if err != nil || again != got {
		t.Fatalf("second Ensure = %q, %v; want %q, nil", again, err, got)
	}
	other := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	again, err = other.Ensure(context.Background())
	if err != nil || again != got {
		t.Fatalf("new manager Ensure = %q, %v; want %q, nil", again, err, got)
	}
	if srv.Hits(archivePath) != 1 {
		t.Fatalf("idempotent Ensure downloaded again: hits = %d", srv.Hits(archivePath))
	}
	state, err = m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !state.Current.VerifiedAt.Equal(verifiedAt) {
		t.Fatalf("idempotent Ensure rewrote state: %v -> %v", verifiedAt, state.Current.VerifiedAt)
	}
}

func TestEnsureConcurrentSingleFlight(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-concurrent"
	zipData, sha := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != archivePath {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		time.Sleep(100 * time.Millisecond)
		http.ServeContent(w, r, target.Archive, time.Time{}, strings.NewReader(string(zipData)))
	}))
	t.Cleanup(srv.Close)

	root := filepath.Join(t.TempDir(), "bun")
	opts := Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha}
	const goroutines = 10
	start := make(chan struct{})
	type result struct {
		path string
		err  error
	}
	results := make(chan result, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			path, err := NewManager(opts).Ensure(context.Background())
			results <- result{path: path, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	want := expectedInstallPath(root, version, sha, target)
	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent Ensure: %v", res.err)
		}
		if res.path != want {
			t.Fatalf("concurrent Ensure path = %q, want %q", res.path, want)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("concurrent Ensure downloads = %d, want 1", got)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("leftover temp files: %v", leftovers)
	}
}

func TestEnsureWaitsForExternalFileLock(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-locked"
	zipData, sha := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)
	srv := newArchiveServer(t, map[string][]byte{archivePath: zipData})
	root := t.TempDir()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := acquireFileLock(context.Background(), filepath.Join(root, ".lock"))
	if err != nil {
		t.Fatalf("acquire external file lock: %v", err)
	}

	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	type result struct {
		path string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		path, err := m.Ensure(context.Background())
		done <- result{path: path, err: err}
	}()

	select {
	case res := <-done:
		release()
		t.Fatalf("Ensure completed while external file lock was held: %q, %v", res.path, res.err)
	case <-time.After(150 * time.Millisecond):
	}
	if hits := srv.TotalHits(); hits != 0 {
		release()
		t.Fatalf("Ensure downloaded while lock was held: hits = %d", hits)
	}
	release()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("Ensure after releasing file lock: %v", res.err)
		}
		want := expectedInstallPath(root, version, sha, target)
		if res.path != want {
			t.Fatalf("Ensure path after lock = %q, want %q", res.path, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ensure did not proceed after external file lock was released")
	}
}

func TestEnsureChecksumMismatchRejectsCorruptedDownload(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-checksum"
	zipData, _ := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)
	srv := newArchiveServer(t, map[string][]byte{archivePath: zipData})
	root := filepath.Join(t.TempDir(), "bun")
	wrong := strings.Repeat("0", 64)
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: wrong})

	path, err := m.Ensure(context.Background())
	if err == nil || path != "" {
		t.Fatalf("Ensure with bad checksum = %q, %v; want error", path, err)
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("checksum error = %v", err)
	}
	if srv.Hits(archivePath) != 1 {
		t.Fatalf("checksum failure retried download: hits = %d", srv.Hits(archivePath))
	}
	state, statusErr := m.Status()
	if statusErr != nil {
		t.Fatal(statusErr)
	}
	if state.Current != nil {
		t.Fatalf("corrupted download produced current state: %+v", state.Current)
	}
	installed := countMatchingFiles(t, root, func(_ string, entry os.DirEntry) bool {
		return entry.Name() == target.BinaryName
	})
	if len(installed) != 0 {
		t.Fatalf("corrupted download left binaries behind: %v", installed)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("corrupted download left temp files: %v", leftovers)
	}
}

func TestEnsureRangeResumeAfterInterruption(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-range"
	zipData, sha := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)
	split := len(zipData) / 2
	if split <= 0 || split >= len(zipData) {
		t.Fatalf("zip too small for resume test: %d bytes", len(zipData))
	}
	wantRange := fmt.Sprintf("bytes=%d-", split)

	var requests atomic.Int32
	var sawRange atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != archivePath {
			http.NotFound(w, r)
			return
		}
		n := requests.Add(1)
		if rng := r.Header.Get("Range"); rng != "" {
			sawRange.Store(rng)
		}
		if n == 1 {
			if r.Header.Get("Range") != "" {
				t.Errorf("first request unexpectedly had Range: %q", r.Header.Get("Range"))
			}
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("response writer does not support hijacking")
				return
			}
			conn, buf, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/zip\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(zipData))
			_, _ = buf.Write(zipData[:split])
			_ = buf.Flush()
			return
		}
		if r.Header.Get("Range") == wantRange {
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", split, len(zipData)-1, len(zipData)))
			w.Header().Set("Content-Length", strconv.Itoa(len(zipData)-split))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(zipData[split:])
			return
		}
		http.ServeContent(w, r, target.Archive, time.Time{}, strings.NewReader(string(zipData)))
	}))
	t.Cleanup(srv.Close)

	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	path, err := m.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure with interrupted download: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("download requests = %d, want 2", requests.Load())
	}
	gotRange, _ := sawRange.Load().(string)
	if gotRange != wantRange {
		t.Fatalf("resumed Range = %q, want %q", gotRange, wantRange)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(fakeBunScript(version, false)) {
		t.Fatal("resumed install does not match archive payload")
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("leftover temp files: %v", leftovers)
	}
}

func TestEnsureDownloadStallTimeoutResumes(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-stall"
	zipData, sha := buildBunZip(t, target, version, false)
	archivePath := archiveRequestPath(version, target.Archive)
	split := len(zipData) / 2
	wantRange := fmt.Sprintf("bytes=%d-", split)

	var requests atomic.Int32
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != archivePath {
			http.NotFound(w, r)
			return
		}
		n := requests.Add(1)
		if rng := r.Header.Get("Range"); rng != "" {
			mu.Lock()
			ranges = append(ranges, rng)
			mu.Unlock()
		}
		if n == 1 {
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Length", strconv.Itoa(len(zipData)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zipData[:split])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		if r.Header.Get("Range") == wantRange {
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", split, len(zipData)-1, len(zipData)))
			w.Header().Set("Content-Length", strconv.Itoa(len(zipData)-split))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(zipData[split:])
			return
		}
		http.ServeContent(w, r, target.Archive, time.Time{}, strings.NewReader(string(zipData)))
	}))
	t.Cleanup(srv.Close)

	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{
		Dir:          root,
		BaseURL:      srv.URL,
		Version:      version,
		SHA256:       sha,
		StallTimeout: 250 * time.Millisecond,
	})
	if _, err := m.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure with stalled download: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("download requests = %d, want 2", requests.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 1 || ranges[0] != wantRange {
		t.Fatalf("ranges = %v, want [%s]", ranges, wantRange)
	}
}
