package version

import (
	"io/fs"
	"path/filepath"
	"time"
)

func SetLockTimeout(d time.Duration) func() {
	previous := lockTimeout
	lockTimeout = d
	return func() { lockTimeout = previous }
}

func ObserveState(check func(name string, writing bool) error) func() {
	read, replace := readStateFile, replaceStateFile
	readStateFile = func(dir fs.FS, name string) ([]byte, error) {
		if err := check(name, false); err != nil {
			return nil, err
		}
		return read(dir, name)
	}
	replaceStateFile = func(tmp, path string) error {
		if err := check(filepath.Base(path), true); err != nil {
			return err
		}
		return replace(tmp, path)
	}
	return func() { readStateFile, replaceStateFile = read, replace }
}
