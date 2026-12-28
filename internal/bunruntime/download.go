package bunruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxArchiveSize       int64 = 200 << 20
	maxDownloadAttempts        = 5
	maxNoProgressRetries       = 3
	downloadBufferSize         = 64 << 10
)

var errStallTimeout = errors.New("download stalled")

type stallReader struct {
	r       io.Reader
	timeout time.Duration
	cancel  context.CancelFunc
}

func (s *stallReader) Read(p []byte) (int, error) {
	if s.timeout <= 0 {
		return s.r.Read(p)
	}
	var fired atomic.Bool
	timer := time.AfterFunc(s.timeout, func() {
		fired.Store(true)
		s.cancel()
	})
	n, err := s.r.Read(p)
	timer.Stop()
	if fired.Load() {
		return n, fmt.Errorf("%w after %s", errStallTimeout, s.timeout)
	}
	return n, err
}

func (m *Manager) httpClient() *http.Client {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient
	}
	return http.DefaultClient
}

func (m *Manager) downloadArchive(ctx context.Context, root, archiveURL, expectedSHA string) (string, error) {
	tmp, err := os.CreateTemp(root, ".crabbro-bun-download-*.part")
	if err != nil {
		return "", fmt.Errorf("create Bun archive temp file: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("close Bun archive temp file: %w", err)
	}
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpName)
		}
	}()

	var lastErr error
	noProgress := 0
	for attempt := 1; attempt <= maxDownloadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		startSize, err := fileSize(tmpName)
		if err != nil {
			return "", fmt.Errorf("stat Bun archive temp file: %w", err)
		}
		newSize, complete, retryable, err := m.fetchAttempt(ctx, tmpName, archiveURL, startSize)
		if err == nil && complete {
			if err := verifyFileDigest(tmpName, expectedSHA); err != nil {
				return "", err
			}
			success = true
			return tmpName, nil
		}
		if err == nil {
			err = errors.New("download completed without a response")
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lastErr = err
		if !retryable {
			return "", fmt.Errorf("download Bun archive %s: %w", archiveURL, err)
		}
		if newSize > startSize {
			noProgress = 0
		} else {
			noProgress++
		}
		if noProgress >= maxNoProgressRetries {
			return "", fmt.Errorf("download Bun archive %s failed after %d attempt(s) without progress: %w", archiveURL, attempt, lastErr)
		}
		if attempt == maxDownloadAttempts {
			return "", fmt.Errorf("download Bun archive %s failed after %d attempt(s): %w", archiveURL, attempt, lastErr)
		}
		if err := waitForRetry(ctx, 25*attempt); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("download Bun archive %s failed: %w", archiveURL, lastErr)
}

// fetchAttempt performs one GET, resuming from the current temp file size when
// possible. It returns the new file size, whether the response completed, and
// whether a failure is transient.
func (m *Manager) fetchAttempt(ctx context.Context, path, archiveURL string, startSize int64) (int64, bool, bool, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return startSize, false, false, fmt.Errorf("open Bun archive temp file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return startSize, false, false, fmt.Errorf("stat Bun archive temp file: %w", err)
	}
	size := info.Size()
	if size > maxArchiveSize {
		return size, false, false, fmt.Errorf("existing Bun archive partial exceeds maximum size of %d bytes", maxArchiveSize)
	}

	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return size, false, false, fmt.Errorf("create download request: %w", err)
	}
	req.Header.Set("User-Agent", "crabbro-bunruntime")
	req.Header.Set("Accept-Encoding", "identity")
	if size > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", size))
	}

	stall := m.stallTimeout()
	var headerStalled atomic.Bool
	var headerTimer *time.Timer
	if stall > 0 {
		headerTimer = time.AfterFunc(stall, func() {
			headerStalled.Store(true)
			cancel()
		})
	}
	resp, err := m.httpClient().Do(req)
	if headerTimer != nil {
		headerTimer.Stop()
	}
	if err != nil {
		if headerStalled.Load() {
			return size, false, true, fmt.Errorf("request headers: %w after %s", errStallTimeout, stall)
		}
		return size, false, true, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if headerStalled.Load() {
		return size, false, true, fmt.Errorf("request headers: %w after %s", errStallTimeout, stall)
	}

	var expectedBody int64 = -1
	switch resp.StatusCode {
	case http.StatusOK:
		if resp.ContentLength >= 0 && resp.ContentLength > maxArchiveSize {
			return size, false, false, fmt.Errorf("Bun archive is too large: %d bytes exceeds %d", resp.ContentLength, maxArchiveSize)
		}
		if size > 0 {
			// The server ignored Range and restarted from byte zero.
			if err := resetTempFile(file); err != nil {
				return size, false, false, err
			}
			size = 0
		}
		expectedBody = resp.ContentLength
	case http.StatusPartialContent:
		start, end, total, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return size, false, true, fmt.Errorf("invalid Content-Range for resumed download: %w", err)
		}
		if start != size {
			return size, false, true, fmt.Errorf("unexpected Content-Range start %d for offset %d", start, size)
		}
		if total >= 0 && total > maxArchiveSize {
			return size, false, false, fmt.Errorf("Bun archive is too large: %d bytes exceeds %d", total, maxArchiveSize)
		}
		expectedBody = end - start + 1
	case http.StatusRequestedRangeNotSatisfiable:
		_, _, total, rangeErr := parseContentRange(resp.Header.Get("Content-Range"))
		if size > 0 && rangeErr == nil && total >= 0 && total == size {
			return size, true, false, nil
		}
		if size > 0 {
			if err := resetTempFile(file); err != nil {
				return size, false, false, err
			}
			return 0, false, true, fmt.Errorf("server rejected resume at byte %d; restarting download", size)
		}
		return size, false, false, fmt.Errorf("server returned HTTP 416 for empty download")
	default:
		err := fmt.Errorf("unexpected HTTP status %s", resp.Status)
		return size, false, retryableStatus(resp.StatusCode), err
	}

	if _, err := file.Seek(size, io.SeekStart); err != nil {
		return size, false, false, fmt.Errorf("seek Bun archive temp file: %w", err)
	}

	reader := &stallReader{r: resp.Body, timeout: stall, cancel: cancel}
	buf := make([]byte, downloadBufferSize)
	remaining := maxArchiveSize - size
	var received int64
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if int64(n) > remaining {
				return size, false, false, fmt.Errorf("Bun archive exceeds maximum size of %d bytes", maxArchiveSize)
			}
			if _, writeErr := file.Write(buf[:n]); writeErr != nil {
				return size, false, false, fmt.Errorf("write Bun archive temp file: %w", writeErr)
			}
			size += int64(n)
			received += int64(n)
			remaining -= int64(n)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return size, false, true, fmt.Errorf("read Bun archive: %w", readErr)
		}
		if remaining == 0 {
			return size, false, false, fmt.Errorf("Bun archive exceeds maximum size of %d bytes", maxArchiveSize)
		}
	}
	if expectedBody >= 0 && received != expectedBody {
		return size, false, true, fmt.Errorf("incomplete Bun archive response: received %d of %d bytes: %w", received, expectedBody, io.ErrUnexpectedEOF)
	}
	if err := file.Sync(); err != nil {
		return size, false, false, fmt.Errorf("fsync Bun archive temp file: %w", err)
	}
	return size, true, false, nil
}

func resetTempFile(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("truncate Bun archive temp file: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek Bun archive temp file: %w", err)
	}
	return nil
}

func parseContentRange(value string) (start, end, total int64, err error) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "bytes ") {
		return 0, 0, 0, fmt.Errorf("missing bytes unit in %q", value)
	}
	rest := strings.TrimSpace(strings.TrimPrefix(value, "bytes "))
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 || slash == len(rest)-1 {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range %q", value)
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])
	if rangePart == "*" {
		total, err = strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total < 0 {
			return 0, 0, 0, fmt.Errorf("malformed Content-Range total in %q", value)
		}
		return -1, -1, total, nil
	}
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 || dash == len(rangePart)-1 {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range span in %q", value)
	}
	start, err = strconv.ParseInt(rangePart[:dash], 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range start in %q", value)
	}
	end, err = strconv.ParseInt(rangePart[dash+1:], 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range end in %q", value)
	}
	total = -1
	if totalPart != "*" {
		total, err = strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total <= end {
			return 0, 0, 0, fmt.Errorf("malformed Content-Range total in %q", value)
		}
	}
	return start, end, total, nil
}

func retryableStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooEarly ||
		code == http.StatusTooManyRequests ||
		code >= 500
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func verifyFileDigest(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open Bun archive for checksum: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash Bun archive: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !equalDigest(got, want) {
		return fmt.Errorf("Bun archive checksum mismatch: got %s, want %s", got, strings.ToLower(want))
	}
	return nil
}
