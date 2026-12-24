package quota

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/lidessen/crabbro/pkg/api"
)

// Keep the existing filename derivation so legacy pending guards remain effective.
func resetGuardID(planID, scope string) string {
	sum := sha256.Sum256([]byte(planID + "\x00" + scope))
	return hex.EncodeToString(sum[:])
}

func (g *resetGate) guardPath(planID, scope string) string {
	return filepath.Join(g.stateDir, resetGuardID(planID, scope))
}

func (g *resetGate) isUncertain(planID, scope string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, err := os.Stat(g.guardPath(planID, scope))
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

var (
	ErrResetGuarded          = errors.New("reset guard requires manual clearance")
	ErrResetGuardID          = errors.New("invalid reset guard ID")
	ErrResetGuardNotFound    = errors.New("reset guard not found")
	errResetGuardUnavailable = errors.New("reset guard unavailable")
)

// beginGuard creates a durable exclusive marker before any upstream request.
func (g *resetGate) beginGuard(planID, scope string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := os.MkdirAll(g.stateDir, 0700); err != nil {
		return errResetGuardUnavailable
	}
	if err := syncDir(filepath.Dir(g.stateDir)); err != nil {
		return errResetGuardUnavailable
	}
	id := resetGuardID(planID, scope)
	file, err := os.OpenFile(filepath.Join(g.stateDir, id), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return ErrResetGuarded
	}
	if err != nil {
		return errResetGuardUnavailable
	}
	writeErr := json.NewEncoder(file).Encode(api.GatewayResetGuard{Plan: planID, Scope: scope})
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || syncDir(g.stateDir) != nil {
		return errResetGuardUnavailable
	}
	g.active[id] = true
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (g *resetGate) endGuard(planID, scope string, remove bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := resetGuardID(planID, scope)
	if remove {
		_ = os.Remove(filepath.Join(g.stateDir, id))
	}
	delete(g.active, id)
}

func validGuardID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == id
}

// ResetGuards lists durable guards, including legacy markers whose metadata
// is unavailable. Active guards are currently owned by a redemption.
func (s *Syncer) ResetGuards() ([]api.GatewayResetGuard, error) {
	g := s.resets
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []api.GatewayResetGuard{}
	entries, err := os.ReadDir(g.stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, errResetGuardUnavailable
	}
	for _, entry := range entries {
		id := entry.Name()
		if !entry.Type().IsRegular() || !validGuardID(id) {
			continue
		}
		guard := api.GatewayResetGuard{ID: id, Active: g.active[id]}
		var stored api.GatewayResetGuard
		if data, err := os.ReadFile(filepath.Join(g.stateDir, id)); err == nil &&
			json.Unmarshal(data, &stored) == nil && resetGuardID(stored.Plan, stored.Scope) == id {
			guard.Plan, guard.Scope = stored.Plan, stored.Scope
		}
		out = append(out, guard)
	}
	return out, nil
}

// ClearResetGuard explicitly removes an inactive guard after reconciliation.
func (s *Syncer) ClearResetGuard(id string) error {
	if !validGuardID(id) {
		return ErrResetGuardID
	}
	g := s.resets
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[id] {
		return ErrResetInFlight
	}
	if err := os.Remove(filepath.Join(g.stateDir, id)); errors.Is(err, os.ErrNotExist) {
		return ErrResetGuardNotFound
	} else if err != nil {
		return errResetGuardUnavailable
	}
	if err := syncDir(g.stateDir); err != nil {
		return errResetGuardUnavailable
	}
	return nil
}
