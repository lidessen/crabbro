// Package bunruntime manages Crabbro's private, checksum-verified Bun runtime.
//
// Callers should use Ensure to obtain an executable Bun path. Managed installs
// live under a private directory, update only after a trial run succeeds, and
// keep the previously verified binary available for rollback.
package bunruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PinnedVersion is the trusted Bun release used by default.
const PinnedVersion = "1.5.0"

// DefaultBaseURL is the download root for official Bun releases.
const DefaultBaseURL = "https://github.com/oven-sh/bun/releases/download"

// Options configures a managed Bun runtime.
type Options struct {
	// Dir overrides the managed root directory. When empty, CRABBRO_BUN_DIR is
	// used, falling back to <home>/.crabbro/runtime/bun.
	Dir string
	// BaseURL overrides the release download root. It is ignored when
	// UpdateRequest.URL is set.
	BaseURL string
	// Version is the desired managed version for Ensure. Empty selects
	// PinnedVersion.
	Version string
	// SHA256 is required when Version is not PinnedVersion. For the pinned
	// version the embedded digest is authoritative.
	SHA256 string
	// HTTPClient overrides the client used for archive downloads.
	HTTPClient *http.Client
	// TrialRun adds an extra verification step after the built-in Bun trial.
	TrialRun func(ctx context.Context, bunPath string) error
	// TrialTimeout bounds each candidate trial run. Zero uses a safe default.
	TrialTimeout time.Duration
	// StallTimeout bounds the time between successful socket reads while
	// downloading an archive. Zero uses a safe default.
	StallTimeout time.Duration
}

// UpdateRequest describes a candidate Bun installation.
type UpdateRequest struct {
	// Version is the candidate release version. Empty selects PinnedVersion.
	Version string
	// SHA256 is the expected archive digest. It is required for non-pinned
	// versions and must match the embedded digest for the pinned version.
	SHA256 string
	// URL optionally overrides the archive download URL.
	URL string
}

// Installation is one verified Bun binary.
type Installation struct {
	Version    string    `json:"version"`
	Target     string    `json:"target"`
	SHA256     string    `json:"sha256,omitempty"`
	Path       string    `json:"path"`
	VerifiedAt time.Time `json:"verified_at"`
}

// State is the persisted view of the managed runtime.
type State struct {
	Current   *Installation `json:"current,omitempty"`
	Previous  *Installation `json:"previous,omitempty"`
	LastError string        `json:"last_error,omitempty"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// Manager owns one managed Bun root directory. It is safe for concurrent use
// across goroutines and processes sharing the same root.
type Manager struct {
	opts Options
}

// NewManager creates a Manager with the supplied options.
func NewManager(opts Options) *Manager {
	return &Manager{opts: opts}
}

// Ensure returns the path to a runnable Bun binary.
//
// CRABBRO_BUN is validated directly when set and never falls back on failure.
// Otherwise the private managed runtime is installed or upgraded on demand.
func Ensure(ctx context.Context) (string, error) {
	return NewManager(Options{}).Ensure(ctx)
}

// Ensure returns a runnable managed Bun path for this manager.
func (m *Manager) Ensure(ctx context.Context) (string, error) {
	override, set, err := bunOverride()
	if err != nil {
		return "", err
	}
	if set {
		return validateOverride(override)
	}
	spec, err := m.specFor(m.opts.Version, m.opts.SHA256, "")
	if err != nil {
		return "", err
	}
	root, unlock, err := m.lockRoot(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()

	return m.ensureLocked(ctx, root, spec)
}

func (m *Manager) ensureLocked(ctx context.Context, root string, spec candidateSpec) (string, error) {
	statePath := stateFile(root)
	state, err := loadState(statePath)
	if err != nil {
		return "", err
	}
	dest := installPath(root, spec)
	if state.Current != nil && matchesInstallation(state.Current, spec, dest) && workingInstall(state.Current) {
		return state.Current.Path, nil
	}

	next, err := m.installLocked(ctx, root, state, spec)
	if err == nil {
		return next.Current.Path, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	cause := err
	promotePrevious := false
	var fallback *Installation
	if workingInstall(state.Current) {
		fallback = state.Current
	} else if workingInstall(state.Previous) {
		fallback = state.Previous
		promotePrevious = true
	}
	if fallback == nil {
		state.LastError = cause.Error()
		state.UpdatedAt = time.Now().UTC()
		if saveErr := writeStateAtomic(statePath, state); saveErr != nil {
			return "", errors.Join(cause, fmt.Errorf("record Bun runtime state: %w", saveErr))
		}
		return "", cause
	}

	if promotePrevious {
		state.Current = state.Previous
		state.Previous = nil
	}
	state.LastError = cause.Error()
	state.UpdatedAt = time.Now().UTC()
	if saveErr := writeStateAtomic(statePath, state); saveErr != nil {
		return "", errors.Join(cause, fmt.Errorf("persist Bun runtime fallback state: %w", saveErr))
	}
	return fallback.Path, nil
}

// Update installs a candidate Bun version, trial-runs it, and switches the
// active version only after every step succeeds. On failure the previous active
// version remains untouched and the failed candidate is removed.
func (m *Manager) Update(ctx context.Context, req UpdateRequest) (State, error) {
	spec, err := m.specFor(req.Version, req.SHA256, req.URL)
	if err != nil {
		return State{}, err
	}
	root, unlock, err := m.lockRoot(ctx)
	if err != nil {
		return State{}, err
	}
	defer unlock()

	statePath := stateFile(root)
	state, err := loadState(statePath)
	if err != nil {
		return State{}, err
	}
	next, err := m.installLocked(ctx, root, state, spec)
	if err == nil {
		return next, nil
	}
	if ctx.Err() != nil {
		return state, ctx.Err()
	}
	state.LastError = err.Error()
	state.UpdatedAt = time.Now().UTC()
	if saveErr := writeStateAtomic(statePath, state); saveErr != nil {
		return state, errors.Join(err, fmt.Errorf("record Bun runtime state: %w", saveErr))
	}
	return state, err
}

// Rollback switches the active version back to the previous verified install
// after confirming it still passes the trial run.
func (m *Manager) Rollback(ctx context.Context) (State, error) {
	root, unlock, err := m.lockRoot(ctx)
	if err != nil {
		return State{}, err
	}
	defer unlock()

	statePath := stateFile(root)
	state, err := loadState(statePath)
	if err != nil {
		return State{}, err
	}
	if state.Previous == nil {
		return state, errors.New("no previous verified Bun version to roll back to")
	}

	original := state
	previous := *state.Previous
	if err := isExecutableFile(previous.Path); err != nil {
		cause := fmt.Errorf("previous Bun %s installation is not runnable: %w", previous.Version, err)
		original.LastError = cause.Error()
		original.UpdatedAt = time.Now().UTC()
		if saveErr := writeStateAtomic(statePath, original); saveErr != nil {
			return original, errors.Join(cause, fmt.Errorf("record Bun runtime state: %w", saveErr))
		}
		return original, cause
	}
	if err := m.runTrial(ctx, previous.Path, previous.Target); err != nil {
		if ctx.Err() != nil {
			return original, ctx.Err()
		}
		cause := fmt.Errorf("cannot roll back to Bun %s: %w", previous.Version, err)
		original.LastError = cause.Error()
		original.UpdatedAt = time.Now().UTC()
		if saveErr := writeStateAtomic(statePath, original); saveErr != nil {
			return original, errors.Join(cause, fmt.Errorf("record Bun runtime state: %w", saveErr))
		}
		return original, cause
	}

	oldCurrent := state.Current
	state.Current = state.Previous
	if workingInstall(oldCurrent) && !sameInstall(oldCurrent, state.Current) {
		state.Previous = oldCurrent
	} else {
		state.Previous = nil
	}
	state.LastError = ""
	state.UpdatedAt = time.Now().UTC()
	if err := writeStateAtomic(statePath, state); err != nil {
		return original, fmt.Errorf("save Bun runtime state: %w", err)
	}
	return state, nil
}

// Status reports the persisted managed runtime state without modifying it.
func (m *Manager) Status() (State, error) {
	root, err := m.rootDir()
	if err != nil {
		return State{}, err
	}
	return loadState(stateFile(root))
}

func (m *Manager) lockRoot(ctx context.Context) (string, func(), error) {
	root, err := m.rootDir()
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, fmt.Errorf("create Bun runtime directory %s: %w", root, err)
	}
	unlock, err := lockDirectory(ctx, root)
	if err != nil {
		return "", nil, err
	}
	if err := cleanupStale(root); err != nil {
		unlock()
		return "", nil, err
	}
	return root, unlock, nil
}

func (m *Manager) rootDir() (string, error) {
	if dir := strings.TrimSpace(m.opts.Dir); dir != "" {
		return filepath.Abs(dir)
	}
	if dir := strings.TrimSpace(os.Getenv("CRABBRO_BUN_DIR")); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for managed Bun: %w", err)
	}
	return filepath.Join(home, ".crabbro", "runtime", "bun"), nil
}

func (m *Manager) baseURL() string {
	base := strings.TrimSpace(m.opts.BaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	return strings.TrimRight(base, "/")
}

func (m *Manager) trialTimeout() time.Duration {
	if m.opts.TrialTimeout > 0 {
		return m.opts.TrialTimeout
	}
	return 15 * time.Second
}

func (m *Manager) stallTimeout() time.Duration {
	if m.opts.StallTimeout > 0 {
		return m.opts.StallTimeout
	}
	return 30 * time.Second
}
