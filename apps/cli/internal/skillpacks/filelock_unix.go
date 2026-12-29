//go:build !windows

package skillpacks

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func tryFileLock(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		// macOS can report this when the holder deletes the file meanwhile.
		if _, dirErr := os.Stat(filepath.Dir(path)); dirErr == nil && errors.Is(err, fs.ErrNotExist) {
			return nil, errLockHeld
		}
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if errors.Is(err, unix.EWOULDBLOCK) {
		err = errLockHeld
	}
	// The previous holder deletes the file, so this may lock one that is gone.
	if err == nil && !isFileAt(file, path) {
		err = errLockHeld
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func releaseFileLock(file *os.File, path string) {
	// Delete before unlocking: afterwards the file may be the next holder's.
	if isFileAt(file, path) {
		_ = os.Remove(path)
	}
	_ = file.Close()
}

func isFileAt(file *os.File, path string) bool {
	opened, err := file.Stat()
	if err != nil {
		return false
	}
	current, err := os.Lstat(path)
	return err == nil && os.SameFile(opened, current)
}

func isTransient(error) bool { return false }
