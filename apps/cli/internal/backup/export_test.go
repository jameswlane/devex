package backup

import (
	"io"
	"os"
	"time"
)

// SetLockTimeout overrides the backup index lock timeout for tests and returns
// a restore function.
func SetLockTimeout(d time.Duration) (restore func()) {
	previous := lockTimeout
	lockTimeout = d
	return func() { lockTimeout = previous }
}

// OnIndexWrite replaces the index write function and returns a restore function.
func OnIndexWrite(fn func(file *os.File, data []byte) error) (restore func()) {
	previous := writeIndexData
	writeIndexData = fn
	return func() { writeIndexData = previous }
}

// SetArchiveLimits overrides the compressed backup limits for tests and returns
// a restore function.
func SetArchiveLimits(fileSize, totalSize int64, files int) (restore func()) {
	prevFile, prevTotal, prevFiles := maxFileSize, maxTotalSize, maxFiles
	maxFileSize, maxTotalSize, maxFiles = fileSize, totalSize, files
	return func() {
		maxFileSize, maxTotalSize, maxFiles = prevFile, prevTotal, prevFiles
	}
}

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
	return writeFile(folder.Root, name, content, info)
}

// PrepareFolders runs the part of a restore that comes before the first file.
func (bm *BackupManager) PrepareFolders(dir string, folders map[string]os.FileMode) error {
	folder, err := openFolder(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	_, err = bm.prepareFolders(folder, folders)
	return err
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

// BeforeRestoring calls fn before name is written into dir and returns a
// restore function. An error of fn makes writing the file fail, as for a file
// of another user.
func BeforeRestoring(dir, name string, fn func() error) (restore func()) {
	previous := writeBackupFile
	writeBackupFile = func(folder *os.Root, file string, content io.Reader, info os.FileInfo) error {
		if folder.Name() == dir && file == name {
			if err := fn(); err != nil {
				return err
			}
		}
		return previous(folder, file, content, info)
	}
	return func() { writeBackupFile = previous }
}
