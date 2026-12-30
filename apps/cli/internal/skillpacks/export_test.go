package skillpacks

import (
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

// ReadFailureForTest is readFailure.
var ReadFailureForTest = readFailure

// TryLockForTest takes the lock at path without waiting. It returns nil when
// the lock is held.
func TryLockForTest(path string) (release func(), err error) {
	release, err = filelock.Try(path)
	if errors.Is(err, filelock.ErrHeld) {
		return nil, nil //nolint:nilnil // nil means held
	}
	return release, err
}
