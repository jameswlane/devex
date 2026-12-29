package skillpacks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	// guardFileName is the file a command locks, next to the lock file of its
	// scope, while it changes skills. It exists only for that long. The lock
	// file can't be locked itself, because every save replaces it.
	guardFileName = ".agent-skills.lock"

	defaultLockTimeout = time.Minute
	lockPollInterval   = 50 * time.Millisecond
	transientRetryTime = 2 * time.Second
)

// errLockHeld is returned by tryFileLock while another command holds the lock.
var errLockHeld = errors.New("held by another command")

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
	deadline := time.Now().Add(timeout)
	for {
		var file *os.File
		err := retryTransient(func() (err error) {
			file, err = tryFileLock(path)
			return err
		})
		if err == nil {
			return func() { releaseFileLock(file, path) }, nil
		}
		if !errors.Is(err, errLockHeld) {
			return nil, fmt.Errorf("lock installed skills with %q: %w", path, err)
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("another devex command is still changing skills after %s (it holds %q); nothing was changed, so run this command again when the other one has finished", timeout, path)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("stopped waiting for another devex command that is changing skills (it holds %q); nothing was changed: %w", path, ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

// retryTransient repeats op for a short time while it fails only because
// another process has the file open, which blocks opening or replacing it on
// Windows.
func retryTransient(op func() error) error {
	deadline := time.Now().Add(transientRetryTime)
	for {
		err := op()
		if err == nil || !isTransient(err) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}
