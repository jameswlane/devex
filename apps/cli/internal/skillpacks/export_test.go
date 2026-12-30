package skillpacks

import "os"

// ReadFailureForTest is readFailure.
var ReadFailureForTest = readFailure

// TryLockForTest takes the lock at path without waiting. It returns nil when
// the lock is held.
func TryLockForTest(path string) (release func(), err error) {
	var file *os.File
	err = retryTransient(func() (err error) {
		file, err = tryFileLock(path)
		return err
	})
	if err == errLockHeld { //nolint:errorlint // tryFileLock returns it unwrapped
		return nil, nil //nolint:nilnil // nil means held
	}
	if err != nil {
		return nil, err
	}
	return func() { releaseFileLock(file, path) }, nil
}
