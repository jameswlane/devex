package settingsfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// MakeBackupDir creates dir for the user only. When dir is DevEx's own folder
// for the backups of desktop, it also closes an existing one to others, because
// an earlier DevEx left it open. It never changes another existing folder.
func MakeBackupDir(dir, desktop string) error {
	if filepath.Clean(dir) == filepath.Join(sdk.PathsForHome("").Backups(), desktop) {
		return MakePrivateDir(dir)
	}
	return os.MkdirAll(dir, 0o700)
}

// MakePrivateDir creates dir for the user only, and closes an existing one to others.
func MakePrivateDir(dir string) error {
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		Tighten(dir, 0o700)
	}
	return err
}

// NewBackup creates an empty file in dir that only the user can read, named
// after prefix, the current time and ext, and returns its path. It never reuses
// an existing file, so a backup can't replace an earlier one. It also closes the
// earlier ones to other users.
func NewBackup(dir, prefix, ext string) (string, error) {
	folder, err := openFolder(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = folder.Close() }()
	tightenBackups(dir, prefix, ext)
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

// tightenBackups closes earlier DevEx backups in dir to other users. The names
// cover older releases, which used only the date.
func tightenBackups(dir, prefix, ext string) {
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
