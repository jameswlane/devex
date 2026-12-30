// Package settingsfile changes settings files that belong to the user, and
// makes sure that the user can always get the old settings back.
package settingsfile

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Replace makes content the whole content of the settings file at path. See Edit.
func Replace(path, content string) ([]sdk.Change, error) {
	return Edit(path, func(string) string { return content })
}

// Edit replaces the settings file at path with what edit returns for its
// current content, which is empty when there is no file. It first saves the
// current content in a new file next to it, prints where, and doesn't touch the
// settings if that fails. A file that already has the new content is left
// alone, and then no change is returned.
func Edit(path string, edit func(old string) string) ([]sdk.Change, error) {
	target, err := resolve(path)
	if err != nil {
		return nil, err
	}
	dir, name := filepath.Split(target)
	folder, err := openFolder(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = folder.Close() }()
	old, err := read(folder, name)
	if err != nil {
		return nil, err
	}
	content := []byte(edit(string(old.content)))
	if old.exists && bytes.Equal(old.content, content) {
		return nil, nil
	}

	// Renaming a complete file over the old one never leaves half a file.
	temporary := "." + name + ".devex-tmp-" + rand.Text()
	defer func() { _ = folder.Remove(temporary) }()
	if err := write(folder, temporary, content, old.mode); err != nil {
		return nil, err
	}
	change := sdk.Change{Kind: "file", Action: "write", Name: path}
	if !old.exists {
		if err := swap(folder, temporary, name, old); err != nil {
			return nil, err
		}
		return []sdk.Change{change}, nil
	}
	// The umask can remove bits that the old file has.
	if err := folder.Chmod(temporary, old.mode); err != nil {
		return nil, err
	}
	saved, err := saveCopy(path, old.content)
	if err != nil {
		return nil, fmt.Errorf("save a copy of %s: %w", path, err)
	}
	if err := swap(folder, temporary, name, old); err != nil {
		_ = os.Remove(saved)
		return nil, err
	}
	fmt.Printf("  Previous %s saved as: %s\n", filepath.Base(path), saved)
	change.Detail = map[string]any{"backup": saved}
	return []sdk.Change{change}, nil
}

// Status is the result status for a command that made changes.
func Status(changes []sdk.Change) sdk.ResultStatus {
	if len(changes) == 0 {
		return sdk.StatusAlreadyInstalled
	}
	return sdk.StatusInstalled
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

// openFolder opens dir, or the current folder when dir is empty.
func openFolder(dir string) (*os.Root, error) {
	if dir == "" {
		dir = "."
	}
	return os.OpenRoot(dir)
}

// openFile opens name in folder. Its errors have the full path.
func openFile(folder *os.Root, name string, flag int, mode fs.FileMode) (*os.File, error) {
	file, err := folder.OpenFile(name, flag, mode)
	var failed *fs.PathError
	if errors.As(err, &failed) {
		return nil, &fs.PathError{Op: "open", Path: filepath.Join(folder.Name(), name), Err: failed.Err}
	}
	return file, err
}

// resolve follows links, also to a missing file, so that a linked settings file
// stays a link and the file it points to changes. It leaves ".." in a link for
// the system to resolve, because the folder before it can be a link too.
func resolve(path string) (string, error) {
	target := path
	for range 40 {
		link, err := os.Readlink(target)
		if err != nil {
			return target, nil // Not a link, or missing.
		}
		if !filepath.IsAbs(link) {
			dir, _ := filepath.Split(target)
			link = dir + link
		}
		target = link
	}
	return "", fmt.Errorf("too many symbolic links in %s", path)
}

type settings struct {
	content []byte
	mode    fs.FileMode
	exists  bool
}

// read also needs write access, because a rename would replace a read-only file.
func read(folder *os.Root, name string) (settings, error) {
	info, err := folder.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return settings{mode: 0o644}, nil
	}
	if err != nil {
		return settings{}, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return settings{}, fmt.Errorf("%s is not a regular file", filepath.Join(folder.Name(), name))
	}
	file, err := openFile(folder, name, os.O_RDWR, 0)
	if err != nil {
		return settings{}, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	return settings{content: content, mode: info.Mode().Perm(), exists: true}, err
}

// swap renames temporary to name, unless the file is no longer what old says.
// A save in the moment between that check and the rename is still lost, because
// there is no portable rename that also compares the old file.
func swap(folder *os.Root, temporary, name string, old settings) error {
	now, err := read(folder, name)
	if err != nil {
		return err
	}
	if now.exists != old.exists || now.mode != old.mode || !bytes.Equal(now.content, old.content) {
		return fmt.Errorf("another program changed %s at the same time; run the command again", filepath.Join(folder.Name(), name))
	}
	return folder.Rename(temporary, name)
}

func saveCopy(path string, content []byte) (string, error) {
	saved, err := NewBackup(filepath.Dir(path), filepath.Base(path)+".devex-backup-", "")
	if err != nil {
		return "", err
	}
	folder, err := openFolder(filepath.Dir(saved))
	if err == nil {
		err = write(folder, filepath.Base(saved), content, 0o600)
		_ = folder.Close()
	}
	if err != nil {
		_ = os.Remove(saved)
		return "", err
	}
	return saved, nil
}

func write(folder *os.Root, name string, content []byte, mode fs.FileMode) error {
	file, err := openFile(folder, name, os.O_WRONLY|os.O_CREATE, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	return errors.Join(err, file.Sync(), file.Close())
}
