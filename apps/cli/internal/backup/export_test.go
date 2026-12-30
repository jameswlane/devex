package backup

import (
	"io"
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

// WriteFile writes name in dir as a restore does, so a spec can look at the
// file while its content is being written.
func WriteFile(dir, name string, content io.Reader, info os.FileInfo) error {
	folder, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	return writeFile(folder, name, content, info)
}

// PrepareFolders runs the part of a restore that comes before the first file.
func (bm *BackupManager) PrepareFolders(dir string, folders map[string]os.FileMode) error {
	folder, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	return bm.prepareFolders(folder, folders)
}

// ReplaceArchive makes compressed backups write to what wrap returns instead
// of the archive file, and returns a restore function.
func ReplaceArchive(wrap func(file io.WriteCloser) io.WriteCloser) (restore func()) {
	previous := createArchive
	createArchive = func(path string) (io.WriteCloser, error) {
		file, err := previous(path)
		if err != nil {
			return nil, err
		}
		return wrap(file), nil
	}
	return func() { createArchive = previous }
}
