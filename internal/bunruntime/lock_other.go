//go:build !unix && !windows

package bunruntime

import (
	"context"
	"errors"
	"os"
)

func acquireFileLock(ctx context.Context, path string) (func(), error) {
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, lockError(path, err)
		}
		if err := waitForRetry(ctx, 25); err != nil {
			return nil, err
		}
	}
}
