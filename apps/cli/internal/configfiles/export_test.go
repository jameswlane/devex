package configfiles

import (
	"errors"
	"os"
)

// FailReplaceForTesting makes the step fail that puts a copy in its place. With
// occupied, a directory takes the place, so the original can't go back either.
func FailReplaceForTesting(occupied bool) (restore func()) {
	original := renameCopy
	renameCopy = func(root *os.Root, _, to string) error {
		if occupied {
			return errors.Join(errors.New("replace failed"), root.Mkdir(to, 0o700))
		}
		return errors.New("replace failed")
	}
	return func() { renameCopy = original }
}
