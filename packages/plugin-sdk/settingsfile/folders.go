package settingsfile

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// OpenRoot follows the top-level dotfiles link. Nested links and special
// files are refused, so every backup we produce can be unpacked safely.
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
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("cannot back up link or special file %s", filepath.Join(dir, path))
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(filepath.Join(name, path))
		if err = w.WriteHeader(h); err != nil || info.IsDir() {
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

// Restore validates the entire archive before saving current settings and
// replacing just the folders in the archive.
func (f Folders) Restore(path string) ([]sdk.Change, error) {
	if err := os.MkdirAll(f.ConfigDir, 0o700); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(f.ConfigDir, ".devex-restore-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	names, err := f.readArchive(path, stage)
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
	root, err := os.OpenRoot(f.ConfigDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err = replaceFolders(root, filepath.Base(stage), names); err != nil {
		return nil, err
	}
	return []sdk.Change{change}, nil
}

// Keep the originals on the same filesystem until every rename succeeds.
func replaceFolders(root *os.Root, stage string, names []string) (err error) {
	var undo [][2]string
	defer func() {
		if err != nil {
			for _, pair := range slices.Backward(undo) {
				err = errors.Join(err, root.Rename(pair[0], pair[1]))
			}
		}
	}()
	move := func(from, to string) error {
		if e := root.Rename(from, to); e != nil {
			return e
		}
		undo = append(undo, [2]string{to, from})
		return nil
	}
	for i, name := range names {
		if err = root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		old := filepath.Join(stage, fmt.Sprintf(".old-%d", i))
		if err = move(name, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err = move(filepath.Join(stage, name), name); err != nil {
			return err
		}
	}
	return nil
}

// RestoreNames checks the archive and lists the folders it would replace,
// without creating a staging folder or writing any settings.
func (f Folders) RestoreNames(path string) ([]string, error) {
	return f.readArchive(path, "")
}

func (f Folders) readArchive(path, stage string) ([]string, error) {
	var root *os.Root
	if stage != "" {
		var err error
		root, err = os.OpenRoot(stage)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
	}
	found := map[string]bool{}
	if err := f.unpack(path, root, found); err != nil {
		return nil, err
	}
	var names []string
	for _, name := range f.Names {
		if found[name] {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errNoFolders
	}
	return names, nil
}

func (f Folders) unpack(path string, root *os.Root, found map[string]bool) error {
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
		if err = f.extract(root, tr, h, found); err != nil {
			return err
		}
	}
	// tar stops at its end marker. Read through gzip's checksum as well.
	_, err = io.Copy(io.Discard, stream)
	if stream.N == 0 {
		return errors.New("settings archive too large")
	}
	return err
}

func (f Folders) extract(root *os.Root, tr *tar.Reader, h *tar.Header, found map[string]bool) error {
	name, err := filepath.Localize(strings.TrimSuffix(h.Name, "/"))
	if err != nil || !filepath.IsLocal(name) {
		return fmt.Errorf("unsafe settings path %q", h.Name)
	}
	index := slices.IndexFunc(f.Names, func(dir string) bool {
		return name == dir && h.Typeflag == tar.TypeDir || strings.HasPrefix(name, dir+string(filepath.Separator))
	})
	if index < 0 {
		return fmt.Errorf("unexpected settings path %q", h.Name)
	}
	if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
		return fmt.Errorf("unsupported link or special file %q", h.Name)
	}
	found[f.Names[index]] = true
	if root == nil {
		return nil
	}
	if h.Typeflag == tar.TypeDir {
		return root.MkdirAll(name, 0o700)
	}
	if err = root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600|fs.FileMode(h.Mode&0o100))
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, tr, h.Size)
	return errors.Join(err, file.Close())
}
