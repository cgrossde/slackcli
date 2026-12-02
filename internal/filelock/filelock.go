// Package filelock provides context-aware cross-process advisory file locks.
package filelock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const retryInterval = 100 * time.Millisecond

// Acquire obtains an exclusive advisory lock for path. The returned release
// function is idempotent. Waiting stops when ctx is cancelled.
func Acquire(ctx context.Context, path string) (func() error, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	ticker := time.NewTicker(retryInterval)
	defer ticker.Stop()
	for {
		locked, lockErr := tryLock(file)
		if lockErr != nil {
			_ = file.Close()
			return nil, fmt.Errorf("lock %s: %w", path, lockErr)
		}
		if locked {
			var once sync.Once
			var releaseErr error
			return func() error {
				once.Do(func() {
					if err := unlock(file); err != nil {
						releaseErr = err
					}
					if err := file.Close(); releaseErr == nil {
						releaseErr = err
					}
				})
				return releaseErr
			}, nil
		}

		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
