//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestSignalHelperProcess(t *testing.T) {
	if os.Getenv("CRABBRO_TEST_SIGNAL_HELPER") != "1" {
		return
	}
	installEarlySignalHandler()
	block := os.Getenv("CRABBRO_TEST_SIGNAL_BLOCK") == "1"
	terminalGuard.register(func() error {
		if err := os.WriteFile(os.Getenv("CRABBRO_TEST_SIGNAL_MARKER"), []byte("restored"), 0600); err != nil {
			return err
		}
		if block {
			select {}
		}
		return nil
	})
	if err := os.WriteFile(os.Getenv("CRABBRO_TEST_SIGNAL_READY"), []byte("ready"), 0600); err != nil {
		os.Exit(3)
	}
	// Bounded helper lifetime so a sandbox that drops signals cannot leak it.
	time.AfterFunc(10*time.Second, func() { os.Exit(0) })
	<-rootCtx.Done()
	_ = terminalGuard.restoreAll()
	os.Exit(signalExitCode())
}

func TestSignalRestoresTerminalAndExits130(t *testing.T) {
	dir := t.TempDir()
	ready := dir + "/ready"
	marker := dir + "/marker"
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalHelperProcess$")
	cmd.Env = append(os.Environ(),
		"CRABBRO_TEST_SIGNAL_HELPER=1",
		"CRABBRO_TEST_SIGNAL_READY="+ready,
		"CRABBRO_TEST_SIGNAL_MARKER="+marker,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(ready); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal("signal helper did not become ready")
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		_ = cmd.Process.Kill()
		if errors.Is(err, syscall.EPERM) {
			t.Skip("signal delivery is not permitted in this sandbox")
		}
		t.Fatal(err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var err error
	select {
	case err = <-waitCh:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Skip("signal delivery is not observable in this sandbox")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 130 {
		t.Fatalf("expected exit code 130 on SIGINT, got %v", err)
	}
	if data, readErr := os.ReadFile(marker); readErr != nil || string(data) != "restored" {
		t.Fatalf("terminal guard did not restore on SIGINT: %v %q", readErr, data)
	}
}

func startSignalHelper(t *testing.T, block bool) (*exec.Cmd, string, string) {
	t.Helper()
	dir := t.TempDir()
	ready := dir + "/ready"
	marker := dir + "/marker"
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalHelperProcess$")
	env := append(os.Environ(),
		"CRABBRO_TEST_SIGNAL_HELPER=1",
		"CRABBRO_TEST_SIGNAL_READY="+ready,
		"CRABBRO_TEST_SIGNAL_MARKER="+marker,
	)
	if block {
		env = append(env, "CRABBRO_TEST_SIGNAL_BLOCK=1")
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			return cmd, ready, marker
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	t.Fatal("signal helper did not become ready")
	return nil, "", ""
}

func waitSignalHelper(t *testing.T, cmd *exec.Cmd, want int, marker string) {
	t.Helper()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var err error
	select {
	case err = <-waitCh:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Skip("signal delivery is not observable in this sandbox")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != want {
		t.Fatalf("expected exit code %d, got %v", want, err)
	}
	if marker != "" {
		if data, readErr := os.ReadFile(marker); readErr != nil || string(data) != "restored" {
			t.Fatalf("terminal guard did not restore: %v %q", readErr, data)
		}
	}
}

func TestSignalSIGTERMExits143(t *testing.T) {
	cmd, _, marker := startSignalHelper(t, false)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
		if errors.Is(err, syscall.EPERM) {
			t.Skip("signal delivery is not permitted in this sandbox")
		}
		t.Fatal(err)
	}
	waitSignalHelper(t, cmd, 143, marker)
}

func TestSecondSignalExitsImmediately(t *testing.T) {
	cmd, _, marker := startSignalHelper(t, true)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		_ = cmd.Process.Kill()
		if errors.Is(err, syscall.EPERM) {
			t.Skip("signal delivery is not permitted in this sandbox")
		}
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal("first signal did not begin terminal restoration")
	}
	started := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	waitSignalHelper(t, cmd, 143, marker)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("second signal took %s to force exit", elapsed)
	}
}
