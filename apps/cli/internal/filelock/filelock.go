package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

const (
	lockPollInterval   = 50 * time.Millisecond
	transientRetryTime = 2 * time.Second
)

// ErrHeld is returned when another command holds the lock.
var ErrHeld = errors.New("held by another command")

// Acquire takes the exclusive lock at path, waiting up to timeout for another
// process to release it. The system releases it when a process dies.
// On a timeout the returned error wraps ErrHeld; when ctx is done first, it is
// ctx.Err().
func Acquire(ctx context.Context, path string, timeout time.Duration) (release func(), err error) {
	release, err = acquire(ctx.Done(), path, timeout)
	if errors.Is(err, errStopped) {
		return nil, ctx.Err()
	}
	return release, err
}

// Wait is Acquire for callers without a context.
func Wait(path string, timeout time.Duration) (release func(), err error) {
	return acquire(nil, path, timeout)
}

var errStopped = errors.New("stopped waiting")

func acquire(stop <-chan struct{}, path string, timeout time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	for {
		release, err := Try(path)
		if !errors.Is(err, ErrHeld) {
			return release, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w after %s", ErrHeld, timeout)
		}
		select {
		case <-stop:
			return nil, errStopped
		case <-time.After(lockPollInterval):
		}
	}
}

// Try takes the exclusive lock at path without waiting. It returns ErrHeld
// when another command holds the lock.
func Try(path string) (release func(), err error) {
	return try(path, true)
}

// TryExisting is Try for a lock file that a dead process may have left behind.
// It never creates the file: when there is none, the error is fs.ErrNotExist.
func TryExisting(path string) (release func(), err error) {
	return try(path, false)
}

func try(path string, create bool) (release func(), err error) {
	var file *os.File
	err = RetryTransient(func() (err error) {
		file, err = tryLock(path, create)
		return err
	})
	if err != nil {
		return nil, err
	}
	return func() { releaseLock(file, path) }, nil
}

// RetryTransient repeats op for a short time while it fails only because
// another process has the file open, which blocks opening or replacing it on
// Windows.
func RetryTransient(op func() error) error {
	deadline := time.Now().Add(transientRetryTime)
	for {
		err := op()
		if err == nil || !isTransient(err) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}
