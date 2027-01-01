package channels

import "os"

// SetOwnerForTest replaces the calls that keep a saved file's owner.
func SetOwnerForTest(owner func(os.FileInfo) (int, int, bool), chown func(*os.File, int, int) error) func() {
	oldOwner, oldChown := configOwner, chownConfig
	configOwner, chownConfig = owner, chown
	return func() { configOwner, chownConfig = oldOwner, oldChown }
}
