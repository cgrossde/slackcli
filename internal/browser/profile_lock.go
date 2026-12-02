package browser

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/cgrossde/slackcli/internal/filelock"
)

const profileLockTimeout = 30 * time.Second

// ProfileDir returns the persistent Chromium profile used by slackcli.
func ProfileDir() (string, error) {
	return chromiumProfileDir()
}

func acquireProfileLock(ctx context.Context, profileDir string) (func() error, error) {
	lockCtx, cancel := context.WithTimeout(ctx, profileLockTimeout)
	defer cancel()

	release, err := filelock.Acquire(lockCtx, filepath.Join(profileDir, "slackcli-profile.lock"))
	if err != nil {
		return nil, fmt.Errorf("waiting for Slack browser authentication to finish: %w", err)
	}
	return release, nil
}
