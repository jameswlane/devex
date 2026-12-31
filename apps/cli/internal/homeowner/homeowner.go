// Package homeowner keeps what the CLI creates in the invoking user's home
// owned by that user when DevEx runs under sudo.
//
// It changes ownership as root inside a tree the user controls, so everything
// goes through open handles: symlinks are never followed, and a file with a
// second hard link, which may live outside the tree, is left alone.
package homeowner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var (
	chownFile      = func(file *os.File, _ string, uid, gid int) error { return file.Chown(uid, gid) }
	geteuid        = os.Geteuid
	runtimeDirBase = "/run/user"
)

// SetChownForTest replaces the handle chown call for unprivileged specs and
// returns a restore function.
func SetChownForTest(fn func(file *os.File, path string, uid, gid int) error) func() {
	previous := chownFile
	chownFile = fn
	return func() { chownFile = previous }
}

// SetEffectiveUIDForTest overrides the effective UID check for specs and
// returns a restore function.
func SetEffectiveUIDForTest(fn func() int) func() {
	previous := geteuid
	geteuid = fn
	return func() { geteuid = previous }
}

// Command describes a command to run as the invoking user when elevated.
type Command struct {
	Name string
	Args []string
	Env  []string
}

// InvokingUser returns the non-root user behind sudo when running elevated on
// Unix, or nil when not running elevated for another account.
func InvokingUser() (*sdk.UserIdentity, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	resolver := sdk.NewPrivilegeResolver()
	if !resolver.Elevated {
		return nil, nil
	}
	identity, err := resolver.ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	if identity.UID == "0" {
		return nil, nil
	}
	return identity, nil
}

// Run executes cmd as the invoking user through sdk.RunOperation with ScopeUser
// when running under sudo, or directly otherwise. When switching users, it sets
// XDG_RUNTIME_DIR=/run/user/<uid> if that directory exists so session-bus tools
// such as gsettings reach the user's session.
func Run(ctx context.Context, cmd Command, streams sdk.OperationIO) error {
	user, err := InvokingUser()
	if err != nil {
		return err
	}
	if user != nil {
		env := append([]string(nil), cmd.Env...)
		if !hasEnvKey(env, "XDG_RUNTIME_DIR") && runtimeDirBase != "" {
			runtimeDir := filepath.Join(runtimeDirBase, user.UID)
			if info, statErr := os.Stat(runtimeDir); statErr == nil && info.IsDir() {
				env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
			}
		}
		return sdk.RunOperation(ctx, sdk.ExecutionRequest{
			Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
			Name:      cmd.Name,
			Args:      cmd.Args,
			Env:       env,
		}, streams)
	}
	c := exec.CommandContext(ctx, cmd.Name, cmd.Args...) //nolint:gosec // callers construct argv directly without a shell
	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}
	c.Stdin, c.Stdout, c.Stderr = streams.Stdin, streams.Stdout, streams.Stderr
	return c.Run()
}

func hasEnvKey(env []string, key string) bool {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

// RunSelf re-invokes the current executable as the invoking user with helperArg
// and request encoded as JSON on stdin, returning its stdout. When the child
// fails and writes to stderr, the stderr text is included in the returned error.
func RunSelf(ctx context.Context, helperArg string, request any) ([]byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate devex executable for %s: %w", helperArg, err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", helperArg, err)
	}
	var stdout, stderr bytes.Buffer
	err = Run(ctx, Command{
		Name: executable,
		Args: []string{helperArg},
	}, sdk.OperationIO{
		Stdin:  bytes.NewReader(payload),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%s: %w", msg, err)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// Own transfers an open file DevEx just created to the invoking user when
// running under sudo. It is a no-op otherwise.
func Own(f *os.File) error {
	h, err := invokingOwner()
	if err != nil || h == nil {
		return err
	}
	return chownFile(f, f.Name(), h.uid, h.gid)
}

// MkdirAllIn is root.MkdirAll that, under sudo, gives each directory it creates
// to the invoking user. Existing directories keep their owner. Like root.MkdirAll
// it passes through symlinks that stay inside root, but never through one in
// place of a directory it hands over.
func MkdirAllIn(root *os.Root, rel string, perm os.FileMode) error {
	h, err := invokingOwner()
	if err != nil {
		return err
	}
	if h == nil {
		return root.MkdirAll(rel, perm)
	}
	dir := "."
	for _, name := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if err := h.mkdirIn(root, dir, name, perm); err != nil {
			return err
		}
		dir = filepath.Join(dir, name)
	}
	// An existing last element may be a file.
	last, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	return last.Close()
}

func (h *home) mkdirIn(root *os.Root, dir, name string, perm os.FileMode) error {
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := parent.Mkdir(name, perm); errors.Is(err, os.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	return h.giveDir(parent, filepath.Join(root.Name(), dir, name), func(*os.Root) error { return nil })
}

// GiveTree hands over the directory DevEx created at rel in root, with
// everything root owns in it, to the user who ran sudo. The directories leading
// to it keep their owner. It is a no-op without sudo.
func GiveTree(root *os.Root, rel string) error {
	h, err := invokingOwner()
	if err != nil || h == nil {
		return err
	}
	parent, err := root.OpenRoot(filepath.Dir(rel))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	path := filepath.Join(root.Name(), rel)
	return h.giveDir(parent, path, func(child *os.Root) error { return h.giveEntries(child, path) })
}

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

// Originals is the folder in an uninstall backup with the copies of the
// application's files. Each copy has the owner of its original.
const Originals = "originals"

// HandBack gives everything root owns in the DevEx directories, and the
// directories leading to them, to the user who ran sudo. It does nothing
// without sudo. The files in uninstall backups keep their owner: the user could
// not read root's originals either.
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

// invokingOwner returns the home and IDs of the user behind sudo without opening
// the home, or nil when DevEx isn't running as root for another user.
func invokingOwner() (*home, error) {
	identity, err := InvokingUser()
	if err != nil || identity == nil {
		return nil, err
	}
	uid, uidErr := strconv.Atoi(identity.UID)
	gid, gidErr := strconv.Atoi(identity.GID)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return nil, fmt.Errorf("resolve owner of %s: %w", identity.HomeDir, err)
	}
	return &home{dir: filepath.Clean(identity.HomeDir), uid: uid, gid: gid}, nil
}

// invokingHome is invokingOwner with the home open.
func invokingHome() (*home, error) {
	h, err := invokingOwner()
	if err != nil || h == nil {
		return nil, err
	}
	// The home itself may be behind a symlink; nothing below it may be.
	h.root, err = os.OpenRoot(h.dir)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (h *home) close() { _ = h.root.Close() }

// give hands over each directory below the home down to dir and, when tree is
// set, everything in dir. A dir that isn't below the home is not ours to
// change, nor are the directories leading to one that doesn't exist.
func (h *home) give(dir string, tree bool) error {
	rel, err := filepath.Rel(h.dir, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return nil //nolint:nilerr // without a relative path, dir is not below the home and not ours to change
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
	if filepath.Base(path) == Originals && filepath.Dir(filepath.Dir(path)) == devexpaths.ForHome(h.dir).Backups() {
		return nil
	}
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
