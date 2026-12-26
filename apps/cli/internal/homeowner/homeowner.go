// Package homeowner keeps what the CLI creates in the invoking user's home
// owned by that user when DevEx runs under sudo.
//
// It changes ownership as root inside a tree the user controls, so everything
// goes through open handles: symlinks are never followed, and a file with a
// second hard link, which may live outside the tree, is left alone.
package homeowner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var (
	chownFile = func(file *os.File, _ string, uid, gid int) error { return file.Chown(uid, gid) }
	geteuid   = os.Geteuid
)

// MkdirAll is os.MkdirAll for directories in the user's home: under sudo, the
// ones root owns on the way to path go to the invoking user. Only creation can
// fail; HandBack reports ownership problems when the command ends.
func MkdirAll(path string, perm os.FileMode) error {
	if err := os.MkdirAll(path, perm); err != nil {
		return err
	}
	if h, err := invokingHome(); err == nil && h != nil {
		defer h.close()
		_ = h.give(path, false)
	}
	return nil
}

// HandBack gives everything root owns in the DevEx directories, and the
// directories leading to them, to the user who ran sudo. It does nothing
// without sudo.
func HandBack() error {
	h, err := invokingHome()
	if err != nil || h == nil {
		return err
	}
	defer h.close()
	dirs := devexpaths.ForHome(h.dir)
	return errors.Join(h.give(dirs.Config, true), h.give(dirs.Data, true), h.give(dirs.State, true), h.give(dirs.Cache, true))
}

type home struct {
	root     *os.Root
	dir      string
	uid, gid int
}

// invokingHome opens the home of the user behind sudo. It returns nil when
// DevEx isn't running as root for another user.
func invokingHome() (*home, error) {
	resolver := sdk.NewPrivilegeResolver()
	if !resolver.Elevated || runtime.GOOS == "windows" {
		return nil, nil
	}
	identity, err := resolver.ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	if identity.UID == "0" {
		return nil, nil
	}
	uid, uidErr := strconv.Atoi(identity.UID)
	gid, gidErr := strconv.Atoi(identity.GID)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return nil, fmt.Errorf("resolve owner of %s: %w", identity.HomeDir, err)
	}
	// The home itself may be behind a symlink; nothing below it may be.
	root, err := os.OpenRoot(identity.HomeDir)
	if err != nil {
		return nil, err
	}
	return &home{root: root, dir: filepath.Clean(identity.HomeDir), uid: uid, gid: gid}, nil
}

func (h *home) close() { _ = h.root.Close() }

// give hands over each directory below the home down to dir and, when tree is
// set, everything in dir. A dir that isn't below the home is not ours to
// change, nor are the directories leading to one that doesn't exist.
func (h *home) give(dir string, tree bool) error {
	rel, err := filepath.Rel(h.dir, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return nil
	}
	if _, err := h.root.Lstat(rel); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	return h.descend(h.root, h.dir, strings.Split(rel, string(os.PathSeparator)), tree)
}

func (h *home) descend(parent *os.Root, path string, names []string, tree bool) error {
	if len(names) == 0 {
		if tree {
			return h.giveEntries(parent, path)
		}
		return nil
	}
	path = filepath.Join(path, names[0])
	return h.giveDir(parent, path, func(child *os.Root) error {
		return h.descend(child, path, names[1:], tree)
	})
}

// giveDir hands over the directory at path, a direct child of parent, and then
// calls inside with it open. A missing directory is not an error.
func (h *home) giveDir(parent *os.Root, path string, inside func(*os.Root) error) error {
	name := filepath.Base(path)
	before, err := parent.Lstat(name)
	if err != nil {
		return ignoreMissing(err)
	}
	if !before.IsDir() {
		return fmt.Errorf("%s is a symlink or not a directory", path)
	}
	// The trailing slash opens directories only: a FIFO swapped in would block.
	child, err := parent.OpenRoot(name + "/")
	if err != nil {
		return ignoreMissing(err)
	}
	defer func() { _ = child.Close() }()
	file, err := child.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, info) {
		return fmt.Errorf("%s changed while it was being opened", path)
	}
	var chownErr error
	if uid, _ := ownerAndLinks(info); uid == geteuid() {
		chownErr = chownFile(file, path, h.uid, h.gid)
	}
	return errors.Join(chownErr, inside(child))
}

func (h *home) giveEntries(dir *os.Root, path string) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	entries, err := file.ReadDir(-1)
	_ = file.Close()
	errs := []error{err}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		switch {
		case entry.IsDir():
			errs = append(errs, h.giveDir(dir, child, func(root *os.Root) error { return h.giveEntries(root, child) }))
		case entry.Type().IsRegular():
			errs = append(errs, h.giveFile(dir, child))
		}
	}
	return errors.Join(errs...)
}

func (h *home) giveFile(dir *os.Root, path string) error {
	name := filepath.Base(path)
	file, err := dir.OpenFile(name, openFlags, 0)
	if err != nil {
		return ignoreMissing(err)
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	// Read the link count through the name, after opening: the handle alone
	// could be a file whose one remaining link is outside this tree.
	info, err := dir.Lstat(name)
	if err != nil {
		return ignoreMissing(err)
	}
	if uid, links := ownerAndLinks(info); !os.SameFile(opened, info) || !info.Mode().IsRegular() || uid != geteuid() || links != 1 {
		return nil
	}
	return chownFile(file, path, h.uid, h.gid)
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
