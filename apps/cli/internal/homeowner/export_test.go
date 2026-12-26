package homeowner

import "os"

// SetChownForTest replaces the handle chown call for unprivileged specs and
// returns a restore function.
func SetChownForTest(fn func(file *os.File, path string, uid, gid int) error) func() {
	previous := chownFile
	chownFile = fn
	return func() { chownFile = previous }
}

// SetEffectiveUIDForTest overrides the effective UID check for specs and
// returns a restore function.
func SetEffectiveUIDForTest(fn func() int) func() {
	previous := geteuid
	geteuid = fn
	return func() { geteuid = previous }
}
