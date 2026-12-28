package opencodeprovider

import (
	"context"
	"errors"

	"github.com/lidessen/crabbro/internal/bunruntime"
)

// ErrNoBun is returned when no usable Bun binary can be located.
var ErrNoBun = errors.New("bun is not installed")

// BunEnsurer resolves an absolute path to a Bun binary. Tests inject a
// deterministic implementation through WithBunEnsurer.
type BunEnsurer func(ctx context.Context) (string, error)

// defaultEnsureBun delegates to the managed, checksum-verified Bun runtime.
// internal/bunruntime.Ensure honors CRABBRO_BUN when set (used by tests).
func defaultEnsureBun(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return bunruntime.Ensure(ctx)
}
