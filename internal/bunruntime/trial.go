package bunruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	trialOutputLimit = 64 << 10
	trialStderrLimit = 2 << 10
)

func (m *Manager) runTrial(ctx context.Context, binary, target string) error {
	trialCtx, cancel := context.WithTimeout(ctx, m.trialTimeout())
	defer cancel()

	versionOutput, err := runTrialCommand(trialCtx, binary, target, "--version")
	if err != nil {
		return err
	}
	version := firstLine(string(versionOutput))
	if !looksLikeBunVersion(version) {
		return fmt.Errorf("bun trial run failed for %s (target %s): unexpected --version output %q", binary, target, truncateText(version, 256))
	}

	evalOutput, err := runTrialCommand(trialCtx, binary, target, "-e", `console.log(JSON.stringify({version: Bun.version}))`)
	if err != nil {
		return err
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(evalOutput), &payload); err != nil {
		return fmt.Errorf("bun trial run failed for %s (target %s): Bun.version probe returned invalid JSON %q: %w", binary, target, truncateText(string(evalOutput), 256), err)
	}
	if strings.TrimSpace(payload.Version) == "" {
		return fmt.Errorf("bun trial run failed for %s (target %s): Bun.version probe returned an empty version", binary, target)
	}

	if m.opts.TrialRun != nil {
		if err := m.opts.TrialRun(trialCtx, binary); err != nil {
			if parentErr := ctx.Err(); parentErr != nil {
				return parentErr
			}
			if errors.Is(trialCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("bun trial run failed for %s (target %s): custom check timed out after %s: %w", binary, target, m.trialTimeout(), err)
			}
			return fmt.Errorf("bun trial run failed for %s (target %s): custom check: %w", binary, target, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func runTrialCommand(ctx context.Context, binary, target string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = filepath.Dir(binary)
	cmd.WaitDelay = 2 * time.Second
	stdout := newCapBuffer(trialOutputLimit)
	stderr := newCapBuffer(trialStderrLimit)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err != nil {
		return nil, trialExecError(ctx, binary, target, err, stderr.String())
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("bun trial run failed for %s (target %s): timed out: %w", binary, target, err)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func trialExecError(ctx context.Context, binary, target string, err error, stderr string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return fmt.Errorf("bun trial run failed for %s (target %s): timed out: %w", binary, target, ctxErr)
		}
		return ctxErr
	}
	diagnostic := describeTrialFailure(err, stderr)
	base := fmt.Errorf("bun trial run failed for %s (target %s): %s: %w", binary, target, diagnostic, err)
	if text := strings.TrimSpace(stderr); text != "" {
		return fmt.Errorf("%w; stderr: %s", base, truncateText(text, trialStderrLimit))
	}
	return base
}

func describeTrialFailure(err error, stderr string) string {
	text := strings.ToLower(err.Error() + " " + stderr)
	switch {
	case errors.Is(err, syscall.ENOENT) || errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
		return "binary or dynamic loader not found (ENOENT); the archive may require a different libc (glibc vs musl) or OS"
	case errors.Is(err, os.ErrPermission) || strings.Contains(text, "permission denied") || strings.Contains(text, "operation not permitted"):
		return "permission denied; ensure the binary is mode 0755 and the filesystem is not mounted noexec"
	case strings.Contains(text, "illegal instruction") || strings.Contains(text, "sigill"):
		return "illegal instruction (SIGILL); this CPU does not support the binary's instruction set, use the baseline build"
	case strings.Contains(text, "exec format error") || strings.Contains(text, "bad cpu type"):
		return "exec format error; binary architecture or OS does not match this machine"
	default:
		return "execution failed"
	}
}

func firstLine(value string) string {
	value = strings.TrimSpace(value)
	if i := strings.IndexAny(value, "\r\n"); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	return value
}

func looksLikeBunVersion(value string) bool {
	if value == "" || value[0] < '0' || value[0] > '9' {
		return false
	}
	dots := 0
	digits := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c == '.' && dots < 2:
			dots++
		case (c == '-' || c == '+') && dots == 2:
			return digits > 0
		default:
			return false
		}
	}
	return dots == 2 && digits > 0
}

func truncateText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "...(truncated)"
}

type capBuffer struct {
	buf   bytes.Buffer
	limit int
}

func newCapBuffer(limit int) *capBuffer {
	return &capBuffer{limit: limit}
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buf.Write(p[:remaining])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *capBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *capBuffer) String() string {
	return b.buf.String()
}
