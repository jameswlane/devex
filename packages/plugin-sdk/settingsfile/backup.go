package settingsfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// MakeBackupDir creates dir for the user only. It also closes an existing
// default folder to others, because an earlier DevEx made it, but never changes
// an existing folder the user chose.
func MakeBackupDir(dir string, isDefault bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if isDefault {
		Tighten(dir, 0o700)
	}
	return nil
}

// NewBackup creates an empty file in dir that only the user can read, named
// after prefix, the current time and ext, and returns its path. It never reuses
// an existing file, so a backup can't replace an earlier one.
func NewBackup(dir, prefix, ext string) (string, error) {
	folder, err := openFolder(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = folder.Close() }()
	stem := prefix + time.Now().Format("2006-01-02-150405")
	name := stem + ext
	for n := 2; ; n++ {
		file, err := openFile(folder, name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return filepath.Join(dir, name), file.Close()
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		name = fmt.Sprintf("%s-%d%s", stem, n, ext)
	}
}

// TightenBackups closes earlier DevEx backups in dir to other users. The names
// cover older releases, which used only the date.
func TightenBackups(dir, prefix, ext string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Printf("Warning: other users may be able to read earlier backups in %s: %v\n", dir, err)
		return
	}
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `\d{4}-\d{2}-\d{2}(-\d{6}(-\d+)?)?` + regexp.QuoteMeta(ext) + `$`)
	for _, entry := range entries {
		if entry.Type().IsRegular() && pattern.MatchString(entry.Name()) {
			Tighten(filepath.Join(dir, entry.Name()), 0o600)
		}
	}
}

// Tighten sets mode on path when other users have access to it. It skips links
// and missing files, and only warns when it fails, because the backup itself
// still works.
func Tighten(path string, mode fs.FileMode) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil && info.Mode()&fs.ModeSymlink == 0 && info.Mode().Perm()&0o077 != 0 {
		err = os.Chmod(path, mode)
	}
	if err != nil {
		fmt.Printf("Warning: other users may be able to read %s: %v\n", path, err)
	}
}
