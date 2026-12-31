package version

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

// errHistoryKept means that the history still names versions that were not
// saved, so their backups have to stay.
var errHistoryKept = errors.New("restoring history also failed")

var (
	lockTimeout      = time.Minute
	readStateFile    = fs.ReadFile
	replaceStateFile = os.Rename
)

// LockConfiguration is shared with undo, add, remove and init.
func LockConfiguration(baseDir string, timeout time.Duration) (func(), error) {
	return lockConfiguration(baseDir, timeout, true)
}

func lockConfiguration(baseDir string, timeout time.Duration, optional bool) (func(), error) {
	dir := StateDir(baseDir)
	path := filepath.Join(dir, ".configuration.lock")
	err := os.MkdirAll(dir, 0750)
	var release func()
	if err == nil {
		release, err = filelock.Wait(path, timeout)
	}
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another devex command is still changing the configuration after %s (it holds %q), so nothing was changed", timeout, path)
	}
	if optional && err != nil {
		return func() {}, nil //nolint:nilerr // recording the operation reports it
	}
	return release, err
}

// Callers that also edit the configuration always lock it first. add, remove
// and init already hold that lock when they call UpdateVersion.
func (vm *VersionManager) lockHistory() (func(), error) {
	dir := filepath.Dir(vm.historyFile)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, ".version-history.lock")
	release, err := filelock.Wait(path, lockTimeout)
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another devex command is still updating the version history after %s (%q is %w), so nothing was changed", lockTimeout, path, filelock.ErrHeld)
	}
	return release, err
}

func (vm *VersionManager) lockChanges() (func(), error) {
	release, err := lockConfiguration(vm.baseDir, lockTimeout, false)
	if err != nil {
		return nil, err
	}
	unlock, err := vm.lockHistory()
	if err != nil {
		release()
		return nil, err
	}
	return func() { unlock(); release() }, nil
}

func readState(path string) ([]byte, error) {
	var data []byte
	err := filelock.RetryTransient(func() (err error) {
		data, err = readStateFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		return err
	})
	return data, err
}

func writeState(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return filelock.RetryTransient(func() error { return replaceStateFile(tmp, path) })
}

func (vm *VersionManager) saveState(history *VersionHistory) error {
	old, err := readState(vm.historyFile)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	data, err := json.MarshalIndent(history, "", "  ")
	if err != nil {
		return err
	}
	current, err := json.MarshalIndent(history.Current, "", "  ")
	if err != nil {
		return err
	}
	if err = writeState(vm.historyFile, data); err != nil {
		return fmt.Errorf("failed to update history: %w", err)
	}
	if err = writeState(vm.versionFile, current); err == nil {
		return nil
	}
	var undo error
	if missing {
		undo = filelock.RetryTransient(func() error { return os.Remove(vm.historyFile) })
	} else {
		undo = writeState(vm.historyFile, old)
	}
	if undo != nil {
		return fmt.Errorf("failed to save version: %w, %w: %w", err, errHistoryKept, undo)
	}
	return fmt.Errorf("failed to save version: %w", err)
}
