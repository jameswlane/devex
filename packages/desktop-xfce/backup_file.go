package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// makeBackupDir creates dir for the user only. It also closes an existing
// default folder to others, because an earlier DevEx made it, but never changes
// an existing folder the user chose.
func makeBackupDir(dir string, isDefault bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if isDefault {
		tighten(dir, 0o700)
	}
	return nil
}

// tighten sets mode on path when other users have access to it. It skips links,
// and only warns when it fails, because the backup itself still works.
func tighten(path string, mode fs.FileMode) {
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&fs.ModeSymlink == 0 && info.Mode().Perm()&0o077 != 0 {
		err = os.Chmod(path, mode)
	}
	if err != nil {
		fmt.Printf("Warning: other users may be able to read %s: %v\n", path, err)
	}
}

// newBackupFile creates an empty file in dir, named after prefix, the current
// time and ext, and returns its path. It never reuses an existing file, so a
// backup can't replace an earlier one.
func newBackupFile(dir, prefix, ext string) (string, error) {
	name := prefix + time.Now().Format("2006-01-02-150405")
	for n := 1; ; n++ {
		path := filepath.Join(dir, name+ext)
		if n > 1 {
			path = filepath.Join(dir, fmt.Sprintf("%s-%d%s", name, n, ext))
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return path, file.Close()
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
			tighten(filepath.Join(dir, entry.Name()), 0o600)
		}
	}
}
