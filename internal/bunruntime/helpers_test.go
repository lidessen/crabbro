package bunruntime

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupCleanEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CRABBRO_BUN", "")
	t.Setenv("CRABBRO_BUN_DIR", "")
}

func requireUnixFake(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake Bun binaries are not used on Windows")
	}
}

func requireUnixPerms() bool {
	return runtime.GOOS != "windows"
}

func testTarget(t *testing.T) platformTarget {
	t.Helper()
	target, err := currentPlatformTarget()
	if err != nil {
		t.Skipf("managed Bun is unsupported on this platform: %v", err)
	}
	return target
}

func archiveEntryName(target platformTarget) string {
	return strings.TrimSuffix(target.Archive, ".zip") + "/" + target.BinaryName
}

func archiveRequestPath(version, archive string) string {
	return "/bun-v" + version + "/" + archive
}

func expectedInstallPath(root, version, sha string, target platformTarget) string {
	return installPath(root, candidateSpec{
		Version:    version,
		Target:     target.Target,
		SHA256:     sha,
		BinaryName: target.BinaryName,
	})
}

func fakeBunScript(version string, failEval bool) []byte {
	eval := fmt.Sprintf("printf '%s\\n' '{\"version\":\"%s\"}'", "%s", version)
	exitCode := 0
	if failEval {
		eval = "echo 'simulated trial failure' >&2"
		exitCode = 9
	}
	return []byte(fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--version" ]; then
  printf '%%s\n' '%s'
  exit 0
fi
if [ "$1" = "-e" ]; then
  %s
  exit %d
fi
echo "unexpected bun args: $*" >&2
exit 2
`, version, eval, exitCode))
}

type testZipEntry struct {
	Name  string
	Data  []byte
	Mode  os.FileMode
	Store bool
}

func buildZipBytes(t *testing.T, entries []testZipEntry) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		method := uint16(zip.Deflate)
		if entry.Store {
			method = zip.Store
		}
		mode := entry.Mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &zip.FileHeader{Name: entry.Name, Method: method}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", entry.Name, err)
		}
		if _, err := w.Write(entry.Data); err != nil {
			t.Fatalf("write zip entry %s: %v", entry.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return append([]byte(nil), data...), hex.EncodeToString(sum[:])
}

func buildBunZip(t *testing.T, target platformTarget, version string, failEval bool) ([]byte, string) {
	t.Helper()
	return buildZipBytes(t, []testZipEntry{{
		Name: archiveEntryName(target),
		Data: fakeBunScript(version, failEval),
		Mode: 0o755,
	}})
}

func buildZipFileFromFile(t *testing.T, sourcePath, entryName, archivePath string) string {
	t.Helper()
	info, err := os.Stat(sourcePath)
	if err != nil {
		t.Fatalf("stat source file: %v", err)
	}
	src, err := os.Open(sourcePath)
	if err != nil {
		t.Fatalf("open source file: %v", err)
	}
	defer src.Close()
	out, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create zip file: %v", err)
	}
	zw := zip.NewWriter(out)
	hdr := &zip.FileHeader{Name: entryName, Method: zip.Store}
	hdr.SetMode(0o755)
	hdr.UncompressedSize64 = uint64(info.Size())
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("create zip header: %v", err)
	}
	if _, err := io.Copy(w, src); err != nil {
		t.Fatalf("copy source into zip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := out.Sync(); err != nil {
		t.Fatalf("sync zip file: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
	sum, err := fileSHA256(archivePath)
	if err != nil {
		t.Fatalf("hash zip file: %v", err)
	}
	return sum
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type archiveServer struct {
	server *httptest.Server
	URL    string
	mu     sync.Mutex
	hits   map[string]int
	ranges map[string][]string
}

func newArchiveServer(t *testing.T, files map[string][]byte) *archiveServer {
	t.Helper()
	s := &archiveServer{
		hits:   make(map[string]int),
		ranges: make(map[string][]string),
	}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		if value := r.Header.Get("Range"); value != "" {
			s.ranges[r.URL.Path] = append(s.ranges[r.URL.Path], value)
		}
		s.mu.Unlock()
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(data))
	}))
	s.URL = s.server.URL
	t.Cleanup(s.server.Close)
	return s
}

func (s *archiveServer) Hits(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *archiveServer) TotalHits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.hits {
		total += n
	}
	return total
}

func (s *archiveServer) Ranges(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ranges[path]...)
}

type fileArchiveServer struct {
	*httptest.Server
	hits atomic.Int32
}

type wrappedFileSeeker struct {
	f *os.File
}

func (r wrappedFileSeeker) Read(p []byte) (int, error) {
	return r.f.Read(p)
}

func (r wrappedFileSeeker) Seek(offset int64, whence int) (int64, error) {
	return r.f.Seek(offset, whence)
}

func newFileArchiveServer(t *testing.T, zipPath string) *fileArchiveServer {
	t.Helper()
	s := &fileArchiveServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		f, err := os.Open(zipPath)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Wrap the file so net/http does not take the sendfile fast path,
		// which is unavailable in some sandboxed test environments.
		http.ServeContent(w, r, filepath.Base(r.URL.Path), info.ModTime(), wrappedFileSeeker{f: f})
	}))
	t.Cleanup(s.Close)
	return s
}

func countMatchingFiles(t *testing.T, root string, match func(path string, entry os.DirEntry) bool) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && match(path, entry) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return found
}

func findLeftoverTempFiles(t *testing.T, root string) []string {
	t.Helper()
	return countMatchingFiles(t, root, func(_ string, entry os.DirEntry) bool {
		return isOwnedTempFile(entry.Name())
	})
}
