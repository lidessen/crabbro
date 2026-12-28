package bunruntime

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

var processLocks sync.Map // map[string]chan struct{}

// lockDirectory serializes operations within this process and across
// processes sharing root.
func lockDirectory(ctx context.Context, root string) (func(), error) {
	root = filepath.Clean(root)
	releaseProcess, err := acquireProcessLock(ctx, root)
	if err != nil {
		return nil, err
	}
	releaseFile, err := acquireFileLock(ctx, filepath.Join(root, ".lock"))
	if err != nil {
		releaseProcess()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			releaseFile()
			releaseProcess()
		})
	}, nil
}

func acquireProcessLock(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	created := make(chan struct{}, 1)
	actual, _ := processLocks.LoadOrStore(key, created)
	sem := actual.(chan struct{})
	select {
	case sem <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-sem
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-sem
		})
	}, nil
}

func waitForRetry(ctx context.Context, delayMillis int) error {
	timer := time.NewTimer(time.Duration(delayMillis) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func lockError(path string, err error) error {
	return fmt.Errorf("lock Bun runtime directory %s: %w", path, err)
}
