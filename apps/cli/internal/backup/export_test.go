package backup

import (
	"os"
	"time"
)

// FailIndexWrites makes index writes stop halfway with err, as on a full
// disk, and returns a restore function.
func FailIndexWrites(err error) (restore func()) {
	previous := writeIndexData
	writeIndexData = func(file *os.File, data []byte) error {
		_, _ = file.Write(data[:len(data)/2])
		return err
	}
	return func() { writeIndexData = previous }
}

// BeforeFreshRestore runs hook once a restore has found no configuration to
// snapshot, and returns a restore function.
func BeforeFreshRestore(hook func(targetDir string)) (restore func()) {
	previous := beforeFreshRestore
	beforeFreshRestore = hook
	return func() { beforeFreshRestore = previous }
}

// FreezeClock makes backup IDs use t as the current time, and returns a
// restore function.
func FreezeClock(t time.Time) (restore func()) {
	previous := now
	now = func() time.Time { return t }
	return func() { now = previous }
}

// WriteFile exposes writeFile, so a spec can look at the file while its
// content is being written.
var WriteFile = writeFile

// PrepareFolders runs the part of a restore that comes before the first file.
func (bm *BackupManager) PrepareFolders(dir string, folders map[string]os.FileMode) error {
	return bm.prepareFolders(dir, folders)
}
