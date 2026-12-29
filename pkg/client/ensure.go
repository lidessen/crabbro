package client

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

// EnsureDaemon returns when /v1/status answers. If the daemon is not running
// it starts crabbrod from beside the current executable, then from PATH, with
// the client's socket and TCP address. The daemon loads its startup MITM
// policy from its state directory.
func (c *Client) EnsureDaemon(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.ping(ctx); err == nil {
		return nil
	}
	bin, err := findDaemonBin()
	if err != nil {
		return err
	}
	uds := c.uds
	if uds == "" {
		uds = expandPath(api.DefaultUDSPath)
	}
	if err := os.MkdirAll(filepath.Dir(uds), 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(filepath.Dir(uds), "crabbrod.log")
	pidPath := filepath.Join(filepath.Dir(uds), "crabbrod.pid")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	argv := []string{"--uds-path", uds}
	if c.tcp != "" && c.tcp != api.DefaultTCPAddr {
		argv = append(argv, "--tcp-addr", c.tcp)
	}
	cmd := exec.Command(bin, argv...)
	detachDaemon(cmd)
	cmd.Stdout = logf
	cmd.Stderr = logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		_ = cmd.Process.Kill()
		_ = os.Remove(pidPath)
		logf.Close()
		return err
	}
	ready := false
	defer func() {
		if !ready {
			_ = cmd.Process.Kill()
			_ = os.Remove(pidPath)
		}
	}()
	logf.Close()

	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	var last error
	for time.Now().Before(deadline) {
		select {
		case err := <-waitCh:
			return fmt.Errorf("daemon exited early (%v); see %s", err, logPath)
		default:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		status, err := c.Status(ctx)
		if err == nil && status.PID == cmd.Process.Pid {
			ready = true
			return nil
		}
		last = err
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case err := <-waitCh:
			timer.Stop()
			return fmt.Errorf("daemon exited early (%v); see %s", err, logPath)
		case <-timer.C:
		}
	}
	if last != nil {
		return fmt.Errorf("daemon did not become ready: %w", last)
	}
	return fmt.Errorf("daemon did not become ready")
}

func (c *Client) ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err := c.Status(ctx)
	return err
}

func findDaemonBin() (string, error) {
	if self, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			self = resolved
		}
		cand := filepath.Join(filepath.Dir(self), "crabbrod")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, nil
		}
	}
	if p, err := exec.LookPath("crabbrod"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("crabbrod not found beside the executable or on PATH")
}
