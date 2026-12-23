package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/lidessen/crabbro/internal/shared"
)

// setupDaemonLog enables rotation when inherited stderr is one of the managed
// daemon log files (background daemon start or LaunchAgent). Foreground runs
// and custom redirections are left alone. Setup failures are reported on the
// inherited stderr and never block daemon startup.
func setupDaemonLog(dir string, stderr *os.File) func() {
	noop := func() {}
	dst, err := stderr.Stat()
	if err != nil || !dst.Mode().IsRegular() {
		return noop
	}
	home, _ := os.UserHomeDir()
	var path string
	for _, candidate := range shared.DaemonLogPaths(dir, home) {
		info, err := os.Stat(candidate)
		if err == nil && os.SameFile(info, dst) {
			path = candidate
			break
		}
	}
	if path == "" {
		return noop
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		log.Printf("daemon log rotation disabled for %s: %v", path, err)
		return noop
	}
	// Existing log files may predate the 0600 requirement or have been created
	// by an external launcher; tighten permissions without blocking startup.
	if err := f.Chmod(0600); err != nil {
		log.Printf("daemon log permissions: chmod 0600 %s: %v", path, err)
	}
	old := log.Writer()
	log.SetOutput(&rotatingLog{file: f, limit: 16 << 20, backups: 3})
	return func() { log.SetOutput(old); f.Close() }
}

type rotatingLog struct {
	mu      sync.Mutex
	file    *os.File
	limit   int64
	backups int
}

func (w *rotatingLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	info, err := w.file.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	written := 0
	for len(p) > 0 {
		if size > 0 && size+int64(len(p)) > w.limit {
			if err := w.rotate(size); err != nil {
				// Preserve the log message if backup creation fails.
				n, writeErr := w.file.Write(p)
				return written + n, errors.Join(err, writeErr)
			}
		}
		// Only records larger than the entire file need to be split.
		chunk := p[:min(int64(len(p)), w.limit)]
		n, err := w.file.Write(chunk)
		written += n
		if err != nil {
			return written, err
		}
		p = p[n:]
		size = int64(n)
	}
	return written, nil
}

// Copy and truncate in place so inherited stdout/stderr keep targeting the
// active log. Bound the first backup even when upgrading a large existing log.
func (w *rotatingLog) rotate(size int64) error {
	path := w.file.Name()
	backup := func(i int) string { return fmt.Sprintf("%s.%d", path, i) }
	tmp, err := os.CreateTemp(filepath.Dir(path), ".crabbrod-log-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n := min(size, w.limit)
	_, err = io.CopyN(tmp, io.NewSectionReader(w.file, size-n, n), n)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	for i := w.backups; i > 1; i-- {
		if err := os.Rename(backup(i-1), backup(i)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(tmp.Name(), backup(1)); err != nil {
		return err
	}
	return w.file.Truncate(0)
}
