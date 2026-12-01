// Package daemonctl manages the local detached daemon process.
package daemonctl

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrManaged reports a live daemon without a detached-process PID file.
var ErrManaged = errors.New("daemon is running without a PID file; stop it using its process manager")

// Stop only signals the process identified by the local PID file. A
// current daemon confirms its PID over the control API; older releases are
// checked by process name so an unrelated process is never signaled blindly.
func Stop(uds string, statusPID func() (int, error)) (int, error) {
	pidPath := filepath.Join(filepath.Dir(uds), "crabbrod.pid")
	b, err := os.ReadFile(pidPath)
	if os.IsNotExist(err) {
		if _, err := statusPID(); err == nil {
			return 0, ErrManaged
		}
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("invalid daemon PID file %s", pidPath)
	}
	currentPID, statusErr := statusPID()
	if statusErr == nil && currentPID != 0 && currentPID != pid {
		return 0, fmt.Errorf("daemon PID file identifies %d, but control API reports %d", pid, currentPID)
	}
	if statusErr != nil || currentPID == 0 {
		name, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || statusErr == nil {
				return 0, fmt.Errorf("cannot identify daemon PID %d: %w", pid, err)
			}
			return 0, os.Remove(pidPath)
		}
		if filepath.Base(strings.TrimSpace(string(name))) != "crabbrod" {
			return 0, fmt.Errorf("PID %d is not crabbrod", pid)
		}
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return 0, err
	}
	if err := proc.Signal(os.Interrupt); err != nil {
		return 0, fmt.Errorf("signal daemon %d: %w", pid, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := statusPID(); err != nil {
			running, err := daemonProcessRunning(pid)
			if err != nil {
				return 0, err
			}
			if !running {
				if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
					return 0, err
				}
				return pid, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, fmt.Errorf("daemon %d did not stop", pid)
}

func daemonProcessRunning(pid int) (bool, error) {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=").Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("check daemon PID %d: %w", pid, err)
	}
	return !strings.HasPrefix(strings.TrimSpace(string(out)), "Z"), nil
}
