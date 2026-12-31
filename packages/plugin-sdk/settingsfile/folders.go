package settingsfile

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Folders lists the settings directories a desktop owns, relative to ConfigDir.
type Folders struct {
	ConfigDir string
	Desktop   string
	Names     []string
}

var errNoFolders = errors.New("no settings folders found")
var errRollback = errors.New("rollback failed")

// Backup archives the existing folders. An empty dir selects DevEx's backup folder.
func (f Folders) Backup(dir string) (string, error) {
	var names []string
	for _, name := range f.Names {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." {
			return "", fmt.Errorf("invalid settings folder %q", name)
		}
		_, err := os.Lstat(filepath.Join(f.ConfigDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", fmt.Errorf("%w in %s (%s)", errNoFolders, f.ConfigDir, strings.Join(f.Names, ", "))
	}
	if dir == "" {
		dir = filepath.Join(sdk.PathsForHome("").Backups(), f.Desktop)
	}
	if err := f.checkBackupDir(dir); err != nil {
		return "", err
	}
	if err := MakeBackupDir(dir, f.Desktop); err != nil {
		return "", err
	}
	path, err := NewBackup(dir, f.Desktop+"-settings-", ".tar.gz")
	if err != nil {
		return "", err
	}
	if err = f.archive(path, names); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// A restore replaces whole folders, including any safety copy inside them.
// Compare both the requested paths and where their existing parents lead.
func (f Folders) checkBackupDir(dir string) error {
	dest, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	resolved, err := resolveParent(dest)
	if err != nil {
		return err
	}
	for _, name := range f.Names {
		path, err := filepath.Abs(filepath.Join(f.ConfigDir, name))
		if err != nil {
			return err
		}
		target, err := resolveParent(path)
		if err != nil {
			return err
		}
		if containsPath(path, dest) || containsPath(target, resolved) {
			return errors.New("choose a backup directory outside the settings folders")
		}
	}
	return nil
}

func containsPath(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func resolveParent(path string) (string, error) {
	var suffix string
	seen := map[string]bool{}
	for !seen[path] {
		seen[path] = true
		// EvalSymlinks alone loses the destination of a dangling link.
		target, err := resolve(path)
		if err != nil {
			return "", err
		}
		resolved, err := filepath.EvalSymlinks(target)
		if err == nil {
			return filepath.Join(resolved, suffix), nil
		}
		parent := filepath.Dir(target)
		if !errors.Is(err, fs.ErrNotExist) || parent == target {
			return "", err
		}
		suffix = filepath.Join(filepath.Base(target), suffix)
		path = parent
	}
	return "", fmt.Errorf("symbolic link loop at %s", path)
}

// Apply the same size limit on creation and restore, including tar headers.
const maxArchiveSize = 1 << 30

type archiveWriter struct {
	io.Writer
	remaining int
}

func (w *archiveWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, errors.New("settings archive exceeds 1 GiB")
	}
	w.remaining -= len(p)
	return w.Writer.Write(p)
}

func (f Folders) archive(path string, names []string) error {
	folder, err := openFolder(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	file, err := openFile(folder, filepath.Base(path), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(file)
	w := tar.NewWriter(&archiveWriter{gz, maxArchiveSize})
	for _, name := range names {
		if err = addFolder(w, filepath.Join(f.ConfigDir, name), name, file); err != nil {
			break
		}
	}
	return errors.Join(err, w.Close(), gz.Close(), file.Sync(), file.Close())
}

// OpenRoot follows the top-level dotfiles link. Keep links inside it as links.
func addFolder(w *tar.Writer, dir, name string, out *os.File) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dest, err := out.Stat()
	if err != nil {
		return err
	}
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if os.SameFile(info, dest) {
			return errors.New("choose a backup directory outside the settings folders")
		}
		h, err := backupHeader(root, filepath.FromSlash(path), filepath.ToSlash(filepath.Join(name, path)), info)
		if err != nil || h == nil {
			return err
		}
		if err = w.WriteHeader(h); err != nil || !info.Mode().IsRegular() {
			return err
		}
		file, err := root.Open(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		_, err = io.CopyN(w, file, info.Size())
		return errors.Join(err, file.Close())
	})
}

func backupHeader(root *os.Root, path, name string, info fs.FileInfo) (*tar.Header, error) {
	var target string
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := root.Readlink(path)
		if err != nil {
			return nil, err
		}
		target = link
		fmt.Printf("  Saving link %s -> %s without the target's contents.\n", name, target)
	case !info.IsDir() && !info.Mode().IsRegular():
		fmt.Printf("  Skipping special file: %s\n", name)
		return nil, nil
	}
	header, err := tar.FileInfoHeader(info, target)
	if err != nil {
		return nil, err
	}
	header.Name = name
	return header, nil
}

// Restore validates the entire archive before saving current settings and
// replacing just the folders in the archive.
func (f Folders) Restore(path string) ([]sdk.Change, error) {
	return f.restore(path, os.Rename)
}

func (f Folders) restore(path string, rename func(string, string) error) ([]sdk.Change, error) {
	if err := os.MkdirAll(f.ConfigDir, 0o700); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(f.ConfigDir, ".devex-restore-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if errors.Is(err, errRollback) {
			return
		}
		if err := os.RemoveAll(stage); err != nil {
			fmt.Printf("  Could not remove staging folder %s. Remove it manually: %v\n", stage, err)
		}
	}()
	links := map[string]string{}
	names, err := f.readArchive(path, stage, links)
	if err != nil {
		return nil, fmt.Errorf("invalid settings backup: %w", err)
	}
	for _, name := range f.Names {
		if !slices.Contains(names, name) {
			fmt.Printf("  Not in backup, left unchanged: %s\n", name)
		}
	}
	saved, err := f.Backup("")
	if err != nil && !errors.Is(err, errNoFolders) {
		return nil, fmt.Errorf("save current settings: %w", err)
	}
	change := sdk.Change{Kind: "file", Action: "restore", Name: path}
	if saved != "" {
		fmt.Printf("  Previous settings saved as: %s\n", saved)
		change.Detail = map[string]any{"backup": saved}
	}
	if err = replaceFolders(f.ConfigDir, stage, names, rename); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(links)) {
		fmt.Printf("  Restored link %s -> %s. The linked file was not changed.\n", name, links[name])
	}
	return []sdk.Change{change}, nil
}

// Keep the originals on the same filesystem until every rename succeeds.
func replaceFolders(dir, stage string, names []string, rename func(string, string) error) (err error) {
	var undo [][2]string
	defer func() {
		if err == nil {
			return
		}
		var rollback error
		for _, pair := range slices.Backward(undo) {
			rollback = errors.Join(rollback, rename(pair[0], pair[1]))
		}
		if rollback != nil {
			err = errors.Join(err, fmt.Errorf("%w, recover original settings from %s: %w", errRollback, stage, rollback))
		}
	}()
	move := func(from, to string) error {
		if e := rename(from, to); e != nil {
			return e
		}
		undo = append(undo, [2]string{to, from})
		return nil
	}
	for i, name := range names {
		if err = os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700); err != nil {
			return err
		}
		incoming := filepath.Join(stage, name)
		target, e := restoreTarget(filepath.Join(dir, name), incoming)
		if e != nil {
			return e
		}
		old := filepath.Join(stage, fmt.Sprintf(".old-%d", i))
		if err = move(target, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err = move(incoming, target); err != nil {
			return err
		}
	}
	return nil
}

// Only resolve a link that already belongs to the user, and only when
// installing a directory. A legacy archive may itself contain a folder link.
func restoreTarget(path, incoming string) (string, error) {
	current, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	staged, err := os.Lstat(incoming)
	if err != nil {
		return "", err
	}
	if staged.IsDir() && current.Mode()&os.ModeSymlink != 0 {
		return filepath.EvalSymlinks(path)
	}
	return path, nil
}

// RestoreNames checks the archive and lists the folders it would replace,
// without creating a staging folder or writing any settings.
func (f Folders) RestoreNames(path string) ([]string, error) {
	return f.readArchive(path, "", nil)
}

func (f Folders) readArchive(path, stage string, links map[string]string) ([]string, error) {
	var root *os.Root
	if stage != "" {
		var err error
		root, err = os.OpenRoot(stage)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
	}
	found := map[string]byte{}
	if err := f.unpack(path, root, found, links); err != nil {
		return nil, err
	}
	var names []string
	for _, name := range f.Names {
		if found[name] != 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errNoFolders
	}
	return names, nil
}

func (f Folders) unpack(path string, root *os.Root, found map[string]byte, links map[string]string) error {
	source, err := openFolder(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	file, err := source.Open(filepath.Base(path))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	// Bound the whole expanded stream, including headers and padding.
	stream := &io.LimitedReader{R: gz, N: maxArchiveSize + 1}
	tr := tar.NewReader(stream)

	remaining := int64(maxArchiveSize)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Size > remaining {
			return errors.New("settings files exceed 1 GiB")
		}
		remaining -= h.Size
		if err = f.extract(root, tr, h, found, links); err != nil {
			return err
		}
	}
	// tar stops at its end marker. Read through gzip's checksum as well.
	_, err = io.CopyN(io.Discard, stream, maxArchiveSize+1)
	if stream.N == 0 {
		return errors.New("settings archive too large")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	// Install symlinks last. No archive entry is ever opened through a link,
	// including a link pointing back inside the staging directory.
	for name, target := range links {
		if err = root.Symlink(target, name); err != nil {
			return err
		}
	}
	return nil
}

func (f Folders) record(h *tar.Header, found map[string]byte) (string, error) {
	name, err := filepath.Localize(strings.TrimSuffix(h.Name, "/"))
	if err != nil || !filepath.IsLocal(name) || name == "." {
		return "", fmt.Errorf("unsafe settings path %q", h.Name)
	}
	if !slices.ContainsFunc(f.Names, func(dir string) bool {
		return name == dir && (h.Typeflag == tar.TypeDir || h.Typeflag == tar.TypeSymlink) || strings.HasPrefix(name, dir+string(filepath.Separator))
	}) {
		return "", fmt.Errorf("unexpected settings path %q", h.Name)
	}
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		if found[dir] != 0 && found[dir] != tar.TypeDir {
			return "", fmt.Errorf("invalid settings parent %q", dir)
		}
		found[dir] = tar.TypeDir
	}
	if found[name] != 0 && (found[name] != tar.TypeDir || h.Typeflag != tar.TypeDir) {
		return "", fmt.Errorf("conflicting settings path %q", name)
	}
	found[name] = h.Typeflag
	return name, nil
}

func (f Folders) extract(root *os.Root, tr *tar.Reader, h *tar.Header, found map[string]byte, links map[string]string) error {
	name, err := f.record(h, found)
	if err != nil {
		return err
	}
	if root != nil {
		if err = root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
	}
	if h.Typeflag == tar.TypeLink {
		return restoreHardLink(root, h.Linkname, name, found)
	}
	if h.Typeflag != tar.TypeSymlink && h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
		return fmt.Errorf("unsupported settings entry %q", name)
	}
	if root == nil {
		return nil
	}
	switch h.Typeflag {
	case tar.TypeSymlink:
		links[name] = h.Linkname
		return nil
	case tar.TypeDir:
		return root.MkdirAll(name, 0o700)
	default:
		return extractFile(root, tr, h, name)
	}
}

func restoreHardLink(root *os.Root, link, name string, found map[string]byte) error {
	target, err := filepath.Localize(link)
	if err != nil || !filepath.IsLocal(target) || found[target] != tar.TypeReg {
		return fmt.Errorf("invalid hard link to %q", link)
	}
	if root == nil {
		return nil
	}
	return root.Link(target, name)
}

func extractFile(root *os.Root, tr *tar.Reader, h *tar.Header, name string) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600|fs.FileMode(h.Mode&0o100))
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, tr, h.Size)
	return errors.Join(err, file.Close())
}
