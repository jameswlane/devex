package utils

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/hookscope"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// HookProtectedPaths are the user files, relative to the home directory, that a
// raw hook must never change. Static validation rejects hooks that name them;
// the guard also catches computed paths and external scripts at run time.
var HookProtectedPaths = []string{
	".bashrc", ".bash_profile", ".bash_login", ".bash_logout", ".profile",
	".zshrc", ".zshenv", ".zprofile", ".zlogin", ".zlogout",
	".config/fish/config.fish",
	".gitconfig", ".config/git/config", ".git-credentials",
	".ssh/config", ".ssh/authorized_keys",
}

// HookScopeError reports protected user files a hook changed. DevEx restores
// them before returning the error, unless Restore lists a failure.
type HookScopeError struct {
	AppName string
	Changed []string
	Restore error
}

func (e *HookScopeError) Error() string {
	app := ""
	if e.AppName != "" {
		app = fmt.Sprintf(" for app %q", e.AppName)
	}
	msg := fmt.Sprintf("install hook%s changed user configuration outside its scope (%s)", app, strings.Join(e.Changed, ", "))
	if e.Restore != nil {
		return msg + fmt.Sprintf("; restoring the original files failed: %v; check these files by hand", e.Restore)
	}
	return msg + "; DevEx restored the original files. Use declarative shell_init, path, alias or config_files instead"
}

func (e *HookScopeError) Unwrap() error { return e.Restore }

// protectedFileState is one protected path: the entry itself (Lstat) and, for a
// regular file or a symlink, the content it resolves to (Stat).
type protectedFileState struct {
	exists     bool
	link       string // symlink target; empty for a regular file
	mode       fs.FileMode
	owner      fileOwnership
	dataExists bool
	dataMode   fs.FileMode
	dataOwner  fileOwnership
	dataID     fileIdentity // inode, to detect a hook-introduced hard link
	data       []byte
	parent     string // resolved parent directory, to detect a swapped parent
	dest       string // resolved symlink destination, to detect a redirected link
}

type hookScopeSnapshot struct {
	home  string
	files map[string]protectedFileState
}

// resolvedDir resolves where dir points, so a parent the hook creates or swaps
// can be compared. Missing components are kept, and a dangling symlink is
// followed, not treated as a missing component.
func resolvedDir(dir string) (string, error) {
	return resolvePath(dir)
}

// resolvePath resolves path one component at a time, in the order the kernel
// does: a symlink is expanded before a following ".." is applied, so
// "alias/../x" with alias -> nested/deep resolves to nested/x. filepath.Join
// and filepath.Dir would clean the ".." first and compare the wrong file.
// Components after the first missing one are kept as written (minus "."), ".." included:
// the kernel cannot step back out of a missing directory, so such a path must
// not compare equal to a reachable one.
func resolvePath(path string) (string, error) {
	return walkPath(path, func(string) error { return nil })
}

var errTooManyLinks = errors.New("too many levels of symbolic links")

// walkPath is resolvePath that also calls visit with every existing component
// it steps on, symlinks included, before following it. The directories leading
// to a visited path are already resolved.
func walkPath(path string, visit func(string) error) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = wd + string(filepath.Separator) + path
	}
	volume := filepath.VolumeName(path)
	resolved := volume + string(filepath.Separator)
	pending := splitPath(path[len(volume):])
	links := 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case ".":
			continue
		case "..":
			// resolved holds no symlinks, so dropping its last component is exact.
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			parts := []string{next}
			for _, rest := range pending {
				if rest != "." {
					parts = append(parts, rest)
				}
			}
			return strings.Join(parts, string(filepath.Separator)), nil
		}
		if err != nil {
			return "", err
		}
		if err := visit(next); err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > 40 {
			return "", errTooManyLinks
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			volume = filepath.VolumeName(target)
			resolved = volume + string(filepath.Separator)
			target = target[len(volume):]
		}
		pending = append(splitPath(target), pending...)
	}
	return resolved, nil
}

func splitPath(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == filepath.Separator })
}

// linkDestination resolves where a symlink at path writes, also when its target
// does not exist.
func linkDestination(path string) (string, error) {
	return resolvePath(path)
}

func readProtectedFile(path string) (protectedFileState, error) {
	parent, err := resolvedDir(filepath.Dir(path))
	if err != nil {
		return protectedFileState{}, err
	}
	state := protectedFileState{parent: parent}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return protectedFileState{}, err
	}
	state.exists, state.mode, state.owner = true, info.Mode(), ownershipOf(info)
	if info.Mode()&fs.ModeSymlink != 0 {
		if state.link, err = os.Readlink(path); err != nil {
			return protectedFileState{}, err
		}
		if state.dest, err = linkDestination(path); err != nil {
			return protectedFileState{}, err
		}
	} else if !info.Mode().IsRegular() {
		return state, nil
	}
	target, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return protectedFileState{}, err
	}
	state.dataExists, state.dataMode, state.dataOwner, state.dataID = true, target.Mode(), ownershipOf(target), identityOf(path, target)
	if target.Mode().IsRegular() {
		if state.data, err = os.ReadFile(path); err != nil {
			return protectedFileState{}, err
		}
	}
	return state, nil
}

func (s protectedFileState) equal(other protectedFileState) bool {
	return s.exists == other.exists && s.link == other.link && s.mode == other.mode && s.owner == other.owner &&
		s.dataExists == other.dataExists && s.dataMode == other.dataMode && s.dataOwner == other.dataOwner &&
		bytes.Equal(s.data, other.data) && s.parent == other.parent && s.dest == other.dest
}

// snapshotHookScope records protected files under home before a hook runs.
func snapshotHookScope(home string) (*hookScopeSnapshot, error) {
	if home == "" {
		return nil, fmt.Errorf("install hook scope guard needs the user's home directory")
	}
	snapshot := &hookScopeSnapshot{home: home, files: map[string]protectedFileState{}}
	for _, rel := range HookProtectedPaths {
		state, err := readProtectedFile(filepath.Join(home, rel))
		if err != nil {
			return nil, fmt.Errorf("install hook scope guard cannot read %s: %w", filepath.Join("~", rel), err)
		}
		snapshot.files[rel] = state
	}
	return snapshot, nil
}

// verify restores every protected file the hook changed and reports them.
func (s *hookScopeSnapshot) verify(appName string) error {
	var changed []string
	var restoreErrs []error
	for rel, before := range s.files {
		path := filepath.Join(s.home, rel)
		after, err := readProtectedFile(path)
		if err == nil && before.equal(after) {
			continue
		}
		changed = append(changed, filepath.Join("~", rel))
		if err := restoreProtectedFile(path, before); err != nil {
			restoreErrs = append(restoreErrs, fmt.Errorf("%s: %w", filepath.Join("~", rel), err))
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	return &HookScopeError{AppName: appName, Changed: changed, Restore: errors.Join(restoreErrs...)}
}

// checkCopyDestination refuses a copy that reaches protected user
// configuration by any route: through a link to it, or by the real path of a
// protected file or directory that is itself a symlink.
func checkCopyDestination(home, destination string) error {
	resolvedHome, err := resolvePath(home)
	if err != nil {
		return err
	}
	resolved, err := resolvePath(destination)
	if err != nil {
		return err
	}
	refuse := func(err error) error {
		return fmt.Errorf("destination resolves to %s: %w", resolved, err)
	}
	if _, err := walkPath(destination, func(path string) error {
		return validateCopyTarget(resolvedHome, path)
	}); err != nil {
		return refuse(err)
	}
	// The final path is not visited when the copy creates it.
	if err := validateCopyTarget(resolvedHome, resolved); err != nil {
		return refuse(err)
	}
	entries, err := os.ReadDir(resolvedHome)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(resolvedHome, entry.Name())
		protected := validateCopyTarget(resolvedHome, link)
		if protected == nil {
			continue
		}
		target, err := resolvePath(link)
		if errors.Is(err, errTooManyLinks) || errors.Is(err, fs.ErrPermission) {
			// The user cannot reach anything through this link, and the
			// destination, which did resolve, is not behind it.
			continue
		}
		if err != nil {
			return err
		}
		if isWithin(resolved, target) {
			return refuse(protected)
		}
	}
	return nil
}

// validateCopyTarget applies the static validation rule for copy hooks to
// path, both as written and relative to home, since home may lie outside the
// absolute paths the rule knows.
func validateCopyTarget(home, path string) error {
	targets := []string{path}
	if rel, err := filepath.Rel(home, path); err == nil {
		targets = append(targets, "$HOME/"+filepath.ToSlash(rel))
	}
	for _, target := range targets {
		command := types.InstallCommand{Copy: &types.CopyCommand{Destination: target}}
		if err := command.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// isWithin reports whether path is dir or lies inside it. Both are resolved.
// Existing directories are compared by identity too, since a file system that
// ignores case has several spellings of one path.
func isWithin(path, dir string) bool {
	dirInfo, dirErr := os.Stat(dir)
	for {
		if path == dir {
			return true
		}
		if dirErr == nil {
			if info, err := os.Stat(path); err == nil && os.SameFile(info, dirInfo) {
				return true
			}
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// guardHookScope runs fn and then verifies and restores the protected files.
// A scope violation is reported even when fn fails, since a hook may write and
// then exit non-zero.
func guardHookScope(home, appName string, fn func() error) error {
	defer hookscope.Hook()()
	snapshot, err := snapshotHookScope(home)
	if err != nil {
		return err
	}
	runErr := fn()
	if scopeErr := snapshot.verify(appName); scopeErr != nil {
		return errors.Join(scopeErr, runErr)
	}
	return runErr
}

func restoreProtectedFile(path string, before protectedFileState) error {
	// Never write through a parent the hook replaced: it may point elsewhere.
	if parent, err := resolvedDir(filepath.Dir(path)); err != nil || parent != before.parent {
		return fmt.Errorf("its parent directory changed; refusing to restore through it")
	}
	current, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	exists := err == nil
	if !before.exists {
		if exists {
			return os.Remove(path)
		}
		return nil
	}
	if before.link != "" {
		if !exists || current.Mode()&fs.ModeSymlink == 0 || readlink(path) != before.link {
			if exists {
				if err := os.Remove(path); err != nil {
					return err
				}
			}
			if err := os.Symlink(before.link, path); err != nil {
				return err
			}
		}
		if err := restoreOwnership(path, before.owner, true); err != nil {
			return err
		}
		// Never write through a link chain the hook repointed elsewhere.
		if dest, err := linkDestination(path); err != nil || dest != before.dest {
			return fmt.Errorf("its symlink now resolves elsewhere; refusing to restore through it")
		}
		if !before.dataExists {
			if _, err := os.Stat(path); err == nil {
				return fmt.Errorf("the hook created the symlink's target; remove it by hand")
			}
			return nil
		}
		// The hook may have written through the link, or removed its target.
		return restoreContent(path, before.data, before.dataMode, before.dataOwner, before.dataID)
	}
	if !before.mode.IsRegular() {
		return fmt.Errorf("cannot restore a non-regular file")
	}
	if exists && !current.Mode().IsRegular() {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return restoreContent(path, before.data, before.mode, before.owner, before.dataID)
}

// restoreContent writes data to path (following a symlink), then restores the
// mode and owner. A hook may have made the file read-only, so make it writable
// first.
func restoreContent(path string, data []byte, mode fs.FileMode, owner fileOwnership, id fileIdentity) error {
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("it is no longer a regular file; refusing to write it")
		}
		// Writing in place would also change every other name of a new inode.
		if introducedHardLink(path, info, id) {
			return fmt.Errorf("it is now a hard link to another file; refusing to write it")
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(path, mode.Perm()); err != nil {
		return err
	}
	return restoreOwnership(path, owner, false)
}

func readlink(path string) string {
	target, _ := os.Readlink(path)
	return target
}
