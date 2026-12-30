package skillpacks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

const (
	// guardFileName is the file a command locks, next to the lock file of its
	// scope, while it changes skills. It exists only for that long. The lock
	// file can't be locked itself, because every save replaces it.
	guardFileName = ".agent-skills.lock"

	defaultLockTimeout = time.Minute
)

// loadForUpdate locks the scope of the lock file at path against other DevEx
// commands and loads it. The caller calls release once its changes are saved.
//
// A dry run changes nothing, so it doesn't lock. Without create, a missing
// directory is not created: it means that nothing is installed.
func (m *Manager) loadForUpdate(ctx context.Context, path string, dryRun, create bool) (lock *LockFile, release func(), err error) {
	release = func() {}
	if !dryRun {
		dir := filepath.Dir(path)
		if create {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, nil, fmt.Errorf("create lock file directory %q: %w", dir, err)
			}
		} else if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			return NewLockFile(), release, nil
		}
		release, err = acquireFileLock(ctx, filepath.Join(dir, guardFileName), m.LockTimeout)
		if err != nil {
			return nil, nil, err
		}
	}
	lock, err = LoadLock(path)
	if err != nil {
		release()
		return nil, nil, err
	}
	return lock, release, nil
}

// acquireFileLock takes the exclusive lock at path, waiting up to timeout for
// another process to release it. The system releases it when a process dies.
func acquireFileLock(ctx context.Context, path string, timeout time.Duration) (func(), error) {
	release, err := filelock.Acquire(ctx, path, timeout)
	if err == nil {
		return release, nil
	}
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another devex command is still changing skills after %s (it holds %q); nothing was changed, so run this command again when the other one has finished", timeout, path)
	}
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil, fmt.Errorf("stopped waiting for another devex command that is changing skills (it holds %q); nothing was changed: %w", path, ctx.Err())
	}
	return nil, fmt.Errorf("lock installed skills with %q: %w", path, err)
}
