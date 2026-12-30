package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// replaceSettings makes content the whole content of the settings file at path.
func replaceSettings(path, content string) ([]sdk.Change, error) {
	return editSettings(path, func(string) string { return content })
}

// editSettings replaces the settings file at path with what edit returns for
// its current content, which is empty when there is no file. It first saves the
// current content in a new file next to it, and doesn't touch the settings if
// that fails. A file that already has the new content is left alone, and then
// no change is returned.
func editSettings(path string, edit func(old string) string) ([]sdk.Change, error) {
	target, err := settingsTarget(path)
	if err != nil {
		return nil, err
	}
	old, mode, err := readSettings(target)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	content := []byte(edit(string(old)))
	if exists && bytes.Equal(old, content) {
		return nil, nil
	}

	// Renaming a complete file over the old one never leaves half a file.
	temporary := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".devex-tmp-"+rand.Text())
	defer func() { _ = os.Remove(temporary) }()
	if err := writeSynced(temporary, content, mode); err != nil {
		return nil, err
	}
	change := sdk.Change{Kind: "file", Action: "write", Name: path}
	if !exists {
		return []sdk.Change{change}, os.Rename(temporary, target)
	}
	// The umask can remove bits that the old file has.
	if err := os.Chmod(temporary, mode); err != nil {
		return nil, err
	}
	saved, err := saveCopy(path, old)
	if err != nil {
		return nil, fmt.Errorf("save a copy of %s: %w", path, err)
	}
	if err := os.Rename(temporary, target); err != nil {
		_ = os.Remove(saved)
		return nil, err
	}
	fmt.Printf("  Previous %s saved as: %s\n", filepath.Base(path), saved)
	change.Detail = map[string]any{"backup": saved}
	return []sdk.Change{change}, nil
}

// settingsStatus is the result status for a command that made changes.
func settingsStatus(changes []sdk.Change) sdk.ResultStatus {
	if len(changes) == 0 {
		return sdk.StatusAlreadyInstalled
	}
	return sdk.StatusInstalled
}

// settingsTarget follows links, also to a missing file, so that a linked
// settings file stays a link and the file it points to changes.
func settingsTarget(path string) (string, error) {
	for target, links := path, 0; links < 40; links++ {
		link, err := os.Readlink(target)
		if err != nil {
			return target, nil // Not a link, or missing.
		}
		if !filepath.IsAbs(link) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(target))
			if err != nil {
				return "", err
			}
			link = filepath.Join(dir, link)
		}
		target = link
	}
	return "", fmt.Errorf("too many symbolic links in %s", path)
}

// readSettings returns the content and permissions of the file at target. It
// also needs write access, because a rename would replace a read-only file. For
// a missing file it returns the permissions of a new one.
func readSettings(target string) ([]byte, fs.FileMode, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, 0o644, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", target)
	}
	file, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	return content, info.Mode().Perm(), err
}

// saveCopy writes content to a new file next to path that only the user can
// read, and returns its path.
func saveCopy(path string, content []byte) (string, error) {
	saved, err := newBackupFile(filepath.Dir(path), filepath.Base(path)+".devex-backup-", "")
	if err != nil {
		return "", err
	}
	err = os.Chmod(saved, 0o600)
	if err == nil {
		err = writeSynced(saved, content, 0o600)
	}
	if err != nil {
		_ = os.Remove(saved)
		return "", err
	}
	return saved, nil
}

func writeSynced(path string, content []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	return errors.Join(err, file.Sync(), file.Close())
}
