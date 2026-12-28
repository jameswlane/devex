package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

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
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return path, file.Close()
	}
}
