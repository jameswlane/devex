package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// BackupManager handles backup and restore operations for uninstall operations
type BackupManager struct {
	backupDir string
	repo      types.Repository
}

const (
	backupManifest = "backup.json"
	backupInfo     = "backup_info.txt"
	backupTime     = "20060102_150405"
	configKind     = "config"
	dataKind       = "data"
)

type backupFile struct {
	Kind     string      `json:"kind"`
	Path     string      `json:"path"`
	Copy     string      `json:"copy"`
	Mode     fs.FileMode `json:"mode"`
	UID      int         `json:"uid"`
	GID      int         `json:"gid"`
	Link     string      `json:"link,omitempty"`
	Modified time.Time   `json:"modified"`
}

// BackupEntry represents a backup entry
type BackupEntry struct {
	AppName      string            `json:"app_name"`
	BackupPath   string            `json:"-"`
	CreatedAt    time.Time         `json:"created_at"`
	PackageInfo  string            `json:"package_info"`
	ConfigFiles  []string          `json:"-"`
	DataFiles    []string          `json:"-"`
	Dependencies []string          `json:"dependencies"`
	Services     []string          `json:"services"`
	Files        []backupFile      `json:"files"`
	Definition   json.RawMessage   `json:"definition,omitempty"`
	Receipt      inventory.Receipt `json:"receipt"`
	Tracked      bool              `json:"tracked"`
	Unfinished   bool              `json:"unfinished"`
	// ConfigSource is the configuration file that listed the application.
	ConfigSource string             `json:"config_source,omitempty"`
	Record       configfiles.Result `json:"config_record"`
	Shells       []string           `json:"shells"`
	// Startup holds the lines the uninstall takes out, by shell.
	Startup map[string][]string `json:"startup,omitempty"`
	legacy  bool
	// damaged says why the manifest can't be used.
	damaged error
}

// NewBackupManager creates a new backup manager instance
func NewBackupManager(repo types.Repository) *BackupManager {
	homeDir, err := devexHomeDir()
	if err != nil {
		return &BackupManager{repo: repo}
	}

	backupDir := devexpaths.ForHome(homeDir).Backups()

	return &BackupManager{
		backupDir: backupDir,
		repo:      repo,
	}
}

// CreateBackup creates a backup of an application before uninstalling
func (bm *BackupManager) CreateBackup(ctx context.Context, target removalTarget) (*BackupEntry, error) {
	app := &target.app
	log.Info("Creating backup for app", "app", app.Name)

	if bm.backupDir == "" {
		return nil, errors.New("cannot determine backup directory")
	}
	now := time.Now()
	safe := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, app.Name)
	base := safe + "_" + now.Format(backupTime)
	if err := homeowner.MkdirAll(bm.backupDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create the backups folder: %w", err)
	}
	parent, err := os.OpenRoot(bm.backupDir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	name := base
	for n := 2; ; n++ {
		err = parent.Mkdir(name, 0700)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create the backup folder %w", nameError(filepath.Join(bm.backupDir, name), err))
	}
	path := filepath.Join(bm.backupDir, name)
	dst, err := parent.OpenRoot(name)
	if err != nil {
		return nil, errors.Join(err, parent.Remove(name))
	}
	defer dst.Close()

	backup := &BackupEntry{
		AppName: app.Name, BackupPath: path, CreatedAt: now,
		Services: getAppServicesForUninstall(app),
	}
	bm.getPackageInfo(ctx, target, backup)
	if err := errors.Join(backup.captureState(ctx, bm.repo, app), backup.copyFiles(ctx, dst, app)); err != nil {
		return nil, errors.Join(err, discardBackup(parent, name, dst))
	}
	if err := bm.saveBackupMetadata(backup, dst); err != nil {
		return nil, errors.Join(err, discardBackup(parent, name, dst))
	}
	log.Info("Backup created successfully", "app", app.Name, "path", path)
	return backup, nil
}

func discardBackup(parent *os.Root, name string, dst *os.Root) error {
	// A copied directory can already have its original read-only mode.
	_ = fs.WalkDir(dst.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && (entry.IsDir() || entry.Type().IsRegular()) {
			return dst.Chmod(filepath.FromSlash(path), 0700)
		}
		return nil
	})
	return parent.RemoveAll(name)
}

func (bm *BackupManager) getPackageInfo(ctx context.Context, target removalTarget, backup *BackupEntry) {
	if len(target.packages) == 0 {
		return
	}
	dm := NewDependencyManager(bm.repo)
	manager, supported := dm.dependencyProvider(target.app.InstallMethod)
	if !supported || manager == "" {
		return
	}
	var info []string
	for _, pkg := range target.packages {
		lines, err := installers.PackageQuery(ctx, manager, sdk.CommandPackageInfo, pkg)
		if err != nil {
			log.Warn("Failed to get package info for backup", "package", pkg, "error", err)
		}
		for _, line := range lines {
			if !slices.Contains(info, line) {
				info = append(info, line)
			}
		}
		deps, err := dm.GetDependents(ctx, manager, pkg)
		if err != nil {
			log.Warn("Failed to get dependencies for backup", "package", pkg, "error", err)
		}
		for _, dep := range deps {
			if dep != "" && !slices.Contains(backup.Dependencies, dep) {
				backup.Dependencies = append(backup.Dependencies, dep)
			}
		}
	}
	backup.PackageInfo = strings.Join(info, "\n")
}

// guardedFolder returns the invoking user's home and dir's place in it. Under
// sudo, root must not follow that user's links out of their home. The root is
// nil when dir needs no guard.
func guardedFolder(dir string) (*os.Root, string, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return nil, "", err
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, "", err
	}
	if user == nil {
		return nil, "", nil
	}
	// os.Root refuses absolute links, even ones that stay in the home.
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, "", err
	}
	if !inside(home, dir) && !inside(resolvedHome, dir) {
		return nil, "", nil
	}
	home = resolvedHome
	var missing string
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			dir = filepath.Join(resolved, missing)
			break
		}
		if !missingPath(err) || dir == filepath.Dir(dir) {
			return nil, "", err
		}
		dir, missing = filepath.Dir(dir), filepath.Join(filepath.Base(dir), missing)
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(home)
	return root, rel, err
}

func inside(folder, path string) bool {
	rel, err := filepath.Rel(folder, path)
	return err == nil && filepath.IsLocal(rel)
}

// openParent opens the folder path is in and returns path's name there.
func openParent(path string) (*os.Root, string, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	root, rel, err := guardedFolder(dir)
	if err != nil {
		return nil, "", err
	}
	if root == nil {
		parent, err := os.OpenRoot(dir)
		return parent, base, err
	}
	defer root.Close()
	parent, err := root.OpenRoot(rel)
	return parent, base, err
}

// makeParent makes the folder path is in. In the home it is private, and
// elsewhere it is as open as the folder around it, for the services that use it.
func makeParent(path string) error {
	dir := filepath.Dir(path)
	root, rel, err := guardedFolder(dir)
	if err != nil {
		return err
	}
	if root != nil {
		defer root.Close()
		return homeowner.MkdirAllIn(root, rel, 0700)
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	if inside(home, dir) {
		return os.MkdirAll(dir, 0700)
	}
	for parent := dir; ; parent = filepath.Dir(parent) {
		info, err := os.Stat(parent)
		if err == nil {
			return os.MkdirAll(dir, info.Mode().Perm())
		}
		if !missingPath(err) || parent == filepath.Dir(parent) {
			return err
		}
	}
}

// withoutName drops the file name from an os.Root error: it is only the last
// part of the path. It leaves errors that say more alone.
func withoutName(err error) error {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) && err.Error() == pathErr.Error() {
		return pathErr.Err
	}
	if errors.As(err, &linkErr) && err.Error() == linkErr.Error() {
		return linkErr.Err
	}
	return err
}

// nameError says which file err is about.
func nameError(path string, err error) error {
	return fmt.Errorf("%s: %w", path, withoutName(err))
}

func missingPath(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func backupSourceInfo(path string) (fs.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("invalid backup source")
	}
	parent, name, err := openParent(path)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return parent.Lstat(name)
}

func backupPaths(app *types.AppConfig, record configfiles.Result) ([]string, []string, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, nil, err
	}
	var configs, data []string
	for _, file := range record.Files {
		if !slices.Contains(configs, file.Destination) {
			configs = append(configs, file.Destination)
		}
	}
	for _, file := range app.ConfigFiles {
		path, err := configfiles.Expand(file.Destination)
		if err != nil || !filepath.IsAbs(path) {
			log.Warn("Invalid config file backup mapping", "app", app.Name, "destination", file.Destination, "error", err)
			continue
		}
		if !slices.Contains(configs, path) {
			configs = append(configs, path)
		}
	}
	for _, file := range app.CleanupFiles {
		if path, err := cleanupPath(file, home); err == nil && !slices.Contains(data, path) {
			data = append(data, path)
		}
	}
	return configs, data, nil
}

func (b *BackupEntry) captureState(ctx context.Context, repo types.Repository, app *types.AppConfig) error {
	if repo != nil {
		row, err := repo.GetApp(app.Name)
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
		b.Tracked = row != nil
		raw, err := repo.Get("installed-app-definition:" + normalizeInstallLookup(app.Name))
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
		b.Definition = json.RawMessage(raw)
		b.Receipt, _ = inventory.ReadReceipt(repo, app.Name)
		b.Unfinished = tui.LifecycleUnfinished(repo, app.Name)
		b.ConfigSource, err = inventory.ReadConfig(repo, app.Name)
		if err != nil {
			return err
		}
	}
	actions, err := installedShellActions(*app)
	if err != nil {
		return err
	}
	removed, err := shellrc.RemoveActions(ctx, actions, shellrc.Actions{}, true)
	b.Startup = map[string][]string{}
	for _, item := range removed {
		shell := ""
		switch filepath.Base(item.Path) {
		case ".bashrc":
			shell = "bash"
		case ".zshrc":
			shell = "zsh"
		case "config.fish":
			shell = "fish"
		}
		b.Shells = append(b.Shells, shell)
		b.Startup[shell] = item.Entries
	}
	return err
}

func (b *BackupEntry) copyFiles(ctx context.Context, dst *os.Root, app *types.AppConfig) error {
	record, err := configfiles.ReadResult(app.Name)
	b.Record = record
	configs, data, pathErr := backupPaths(app, record)
	return errors.Join(err, pathErr,
		b.copyPaths(ctx, dst, configKind, configs, &b.ConfigFiles),
		b.copyPaths(ctx, dst, dataKind, data, &b.DataFiles))
}

func (b *BackupEntry) copyPaths(ctx context.Context, dst *os.Root, kind string, paths []string, saved *[]string) error {
	var failures []error
	for i, path := range paths {
		info, err := backupSourceInfo(path)
		if missingPath(err) {
			continue
		}
		if err != nil {
			err = nameError(path, err)
		} else {
			err = b.copyPath(ctx, dst, kind, path, i+1, info)
		}
		if err != nil {
			failures = append(failures, err)
		} else if info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) == 0 {
			*saved = append(*saved, path)
		}
	}
	return errors.Join(failures...)
}

func (b *BackupEntry) copyPath(ctx context.Context, dst *os.Root, kind, path string, n int, info fs.FileInfo) error {
	if info.IsDir() {
		src, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nameError(path, err)
		}
		backups, err := filepath.EvalSymlinks(filepath.Dir(b.BackupPath))
		if err != nil {
			return nameError(path, err)
		}
		if rel, err := filepath.Rel(src, backups); err == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("%s: contains the backups folder %s", path, backups)
		}
	}
	parent, name, err := openParent(path)
	if err != nil {
		return nameError(path, err)
	}
	defer parent.Close()
	if info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 {
		return b.copyTree(ctx, parent, name, dst, backupFile{Path: path}, info)
	}
	folder := filepath.Join(homeowner.Originals, kind, strconv.Itoa(n))
	if err := homeowner.MkdirAllIn(dst, folder, 0700); err != nil {
		return nameError(path, err)
	}
	return b.copyTree(ctx, parent, name, dst, backupFile{Kind: kind, Path: path, Copy: filepath.Join(folder, name)}, info)
}

// copyTree copies name in src to file.Copy in dst and records it. Its errors
// name every file that could not be copied.
func (b *BackupEntry) copyTree(ctx context.Context, src *os.Root, name string, dst *os.Root, file backupFile, info fs.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return nameError(file.Path, err)
	}
	file.Mode, file.Modified = info.Mode(), info.ModTime()
	file.UID, file.GID, _ = homeowner.Owner(info)
	if info.IsDir() {
		if err := b.copyChildren(ctx, src, name, dst, file); err != nil {
			return err
		}
	} else if info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 {
		fmt.Printf("  Not in the backup: %s, a socket or pipe without content\n", file.Path)
		return nil
	} else if err := file.copyFrom(src, name, dst); err != nil {
		return nameError(file.Path, err)
	}
	if err := file.copyAttributes(dst); err != nil {
		return nameError(file.Path, err)
	}
	b.Files = append(b.Files, file)
	return nil
}

func (f *backupFile) copyFrom(src *os.Root, name string, dst *os.Root) error {
	switch {
	case f.Mode.IsRegular():
		return copyRegular(src, name, dst, f.Copy)
	case f.Mode&fs.ModeSymlink != 0:
		var err error
		if f.Link, err = src.Readlink(name); err != nil {
			return err
		}
		return dst.Symlink(f.Link, f.Copy)
	}
	return fmt.Errorf("unsupported file type %s", f.Mode)
}

func (f backupFile) copyAttributes(dst *os.Root) error {
	if f.UID >= 0 && os.Geteuid() == 0 {
		if err := dst.Lchown(f.Copy, f.UID, f.GID); err != nil {
			return err
		}
	}
	if f.Mode&fs.ModeSymlink != 0 {
		return nil
	}
	if err := dst.Chmod(f.Copy, f.Mode); err != nil {
		return err
	}
	return dst.Chtimes(f.Copy, f.Modified, f.Modified)
}

func (b *BackupEntry) copyChildren(ctx context.Context, src *os.Root, name string, dst *os.Root, dir backupFile) error {
	if err := dst.Mkdir(dir.Copy, 0700); err != nil {
		return nameError(dir.Path, err)
	}
	children, err := fs.ReadDir(src.FS(), filepath.ToSlash(name))
	if err != nil {
		return nameError(dir.Path, err)
	}
	var failures []error
	for _, child := range children {
		file := backupFile{Kind: dir.Kind, Path: filepath.Join(dir.Path, child.Name()), Copy: filepath.Join(dir.Copy, child.Name())}
		info, err := src.Lstat(filepath.Join(name, child.Name()))
		if err != nil {
			failures = append(failures, nameError(file.Path, err))
			continue
		}
		failures = append(failures, b.copyTree(ctx, src, filepath.Join(name, child.Name()), dst, file, info))
	}
	return errors.Join(failures...)
}

func copyRegular(src *os.Root, name string, dst *os.Root, copyPath string) error {
	before, err := src.Lstat(name)
	if err != nil {
		return err
	}
	in, err := src.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	// Root must not copy what a link put there in the meantime points to.
	if opened, err := in.Stat(); err != nil {
		return err
	} else if !os.SameFile(before, opened) {
		return errors.New("it changed while it was being copied")
	}
	out, err := dst.OpenFile(copyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = dst.Remove(copyPath)
	}
	return err
}

func (bm *BackupManager) saveBackupMetadata(backup *BackupEntry, dst *os.Root) error {
	content := fmt.Sprintf(`DevEx Backup Information
App Name: %s
Created: %s
Backup Path: %s
Package Info: %s
Dependencies: %s
Services: %s
Config Files: %d files
Data Files: %d files
`,
		backup.AppName,
		backup.CreatedAt.Format(time.RFC3339),
		backup.BackupPath,
		strings.Split(backup.PackageInfo, "\n")[0], // First line only
		strings.Join(backup.Dependencies, ", "),
		strings.Join(backup.Services, ", "),
		len(backup.ConfigFiles),
		len(backup.DataFiles),
	)

	if err := dst.WriteFile(backupInfo, []byte(content), 0600); err != nil {
		return err
	}
	data, err := json.MarshalIndent(backup, "", "  ")
	if err != nil {
		return err
	}
	return dst.WriteFile(backupManifest, data, 0600)
}

// ListBackups returns uninstall backups newest first. Other backup commands share this directory.
func (bm *BackupManager) ListBackups() ([]BackupEntry, error) {
	if bm.backupDir == "" {
		return nil, errors.New("cannot determine backup directory")
	}
	root, err := os.OpenRoot(bm.backupDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var backups []BackupEntry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		b := readBackup(root, entry.Name())
		if b.AppName == "" {
			continue
		}
		b.BackupPath = filepath.Join(bm.backupDir, entry.Name())
		if b.damaged != nil {
			b.damaged = nameError(filepath.Join(b.BackupPath, backupManifest), b.damaged)
		}
		backups = append(backups, b)
	}
	slices.SortFunc(backups, func(a, b BackupEntry) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return backups, nil
}

// backupFolder matches <application>_<date>_<time>, with -2 and so on for more
// backups in the same second.
var backupFolder = regexp.MustCompile(`^(.+)_(\d{8}_\d{6})(?:-\d+)?$`)

// readBackup reads the backup in name. It has no application name when name is
// not an uninstall backup. One without a manifest is from an earlier version.
func readBackup(root *os.Root, name string) BackupEntry {
	var fromName BackupEntry
	if m := backupFolder.FindStringSubmatch(name); m != nil {
		if created, err := time.ParseInLocation(backupTime, m[2], time.Local); err == nil {
			fromName = BackupEntry{AppName: m[1], CreatedAt: created}
		}
	}
	b, err := readManifest(root, filepath.Join(name, backupManifest))
	if err == nil {
		return b
	}
	if errors.Is(err, fs.ErrNotExist) {
		fromName.legacy, fromName.Tracked = true, true
	} else {
		fromName.damaged = err
	}
	return fromName
}

func readManifest(root *os.Root, path string) (BackupEntry, error) {
	var b BackupEntry
	info, err := root.Lstat(path)
	if err != nil {
		return b, err
	}
	if !info.Mode().IsRegular() {
		return b, errors.New("not a regular file")
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return b, err
	}
	if b.AppName == "" || b.CreatedAt.IsZero() {
		return b, errors.New("missing application name or backup time")
	}
	return b, nil
}

// CleanupOldBackups removes backups older than the specified duration
func (bm *BackupManager) CleanupOldBackups(maxAge time.Duration) error {
	backups, err := bm.ListBackups()
	if err != nil {
		return fmt.Errorf("failed to list backups: %w", err)
	}

	cutoff := time.Now().Add(-maxAge)
	removed := 0

	for _, backup := range backups {
		if backup.CreatedAt.Before(cutoff) {
			if err := os.RemoveAll(backup.BackupPath); err != nil {
				log.Warn("Failed to remove old backup", "path", backup.BackupPath, "error", err)
			} else {
				log.Info("Removed old backup", "app", backup.AppName, "created", backup.CreatedAt)
				removed++
			}
		}
	}

	if removed > 0 {
		log.Info("Cleaned up old backups", "removed", removed)
	}

	return nil
}

func (f backupFile) check(src *os.Root) error {
	if !filepath.IsLocal(f.Copy) || !filepath.IsAbs(f.Path) || filepath.Clean(f.Path) != f.Path || filepath.Dir(f.Path) == f.Path {
		return errors.New("invalid path in backup")
	}
	info, err := src.Lstat(f.Copy)
	if err != nil {
		return err
	}
	if info.Mode().Type() != f.Mode.Type() {
		return errors.New("backup copy has a different file type")
	}
	switch {
	case f.Mode.IsDir(), f.Mode.IsRegular():
		return nil
	case f.Mode&fs.ModeSymlink != 0:
		target, err := src.Readlink(f.Copy)
		if err != nil {
			return err
		}
		if target == f.Link {
			return nil
		}
	}
	return errors.New("invalid backup copy")
}

func matchesCopy(src *os.Root, f backupFile, dst *os.Root, name string) bool {
	info, err := dst.Lstat(name)
	if err != nil || info.Mode().Type() != f.Mode.Type() {
		return false
	}
	if f.Mode.IsDir() {
		return true
	}
	if f.Mode&fs.ModeSymlink != 0 {
		target, err := dst.Readlink(name)
		return err == nil && target == f.Link
	}
	hash := func(root *os.Root, path string) ([]byte, error) {
		file, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		h := sha256.New()
		_, err = io.Copy(h, file)
		return h.Sum(nil), err
	}
	a, err := hash(src, f.Copy)
	if err != nil {
		return false
	}
	b, err := hash(dst, name)
	return err == nil && bytes.Equal(a, b)
}

func (f backupFile) setOwner(dst *os.Root, name string) error {
	if f.UID < 0 {
		return nil
	}
	info, err := dst.Lstat(name)
	if err != nil {
		return err
	}
	uid, gid, ok := homeowner.Owner(info)
	if !ok || (f.UID == uid && f.GID == gid) {
		return nil
	}
	if err := dst.Lchown(name, f.UID, f.GID); err != nil {
		return fmt.Errorf("could not restore the owner, try sudo: %w", withoutName(err))
	}
	return nil
}

func (f backupFile) setMode(dst *os.Root, name string, times bool) error {
	if f.Mode&fs.ModeSymlink != 0 {
		return nil
	}
	// Changing nothing also needs ownership, so only change what differs.
	info, err := dst.Lstat(name)
	if err != nil {
		return withoutName(err)
	}
	if info.Mode() != f.Mode {
		if err := dst.Chmod(name, f.Mode); err != nil {
			return fmt.Errorf("could not restore the permissions: %w", withoutName(err))
		}
	}
	if times && !info.ModTime().Equal(f.Modified) {
		if err := dst.Chtimes(name, f.Modified, f.Modified); err != nil {
			return fmt.Errorf("could not restore the modification time: %w", withoutName(err))
		}
	}
	return nil
}

// openUp lets the files of an existing folder be restored. finishDirectory sets
// its permissions afterwards.
func openUp(dst *os.Root, name string) error {
	info, err := dst.Lstat(name)
	if err != nil {
		return withoutName(err)
	}
	if info.Mode()&0700 == 0700 {
		return nil
	}
	return withoutName(dst.Chmod(name, 0700))
}

func (f backupFile) finishDirectory() error {
	dst, name, err := openParent(f.Path)
	if err != nil {
		return err
	}
	defer dst.Close()
	return errors.Join(f.setOwner(dst, name), f.setMode(dst, name, true))
}

func (f backupFile) stage(src, dst *os.Root, tmp string) error {
	switch {
	case f.Mode.IsDir():
		return dst.Mkdir(tmp, 0700)
	case f.Mode&fs.ModeSymlink != 0:
		return dst.Symlink(f.Link, tmp)
	default:
		return copyRegular(src, f.Copy, dst, tmp)
	}
}

func (f backupFile) keepExisting(dst *os.Root, name, previous string) (string, error) {
	if _, err := dst.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	keep := name + "." + time.Now().UTC().Format("20060102T150405.000000000") + ".devex-bak"
	if previous != "" && filepath.Dir(previous) == filepath.Dir(f.Path) && strings.HasPrefix(previous, f.Path+".") && strings.HasSuffix(previous, ".devex-bak") {
		if _, err := dst.Lstat(filepath.Base(previous)); errors.Is(err, fs.ErrNotExist) {
			keep = filepath.Base(previous)
		}
	}
	if _, err := dst.Lstat(keep); !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("cannot safely save existing file at %s", keep)
	}
	if err := dst.Rename(name, keep); err != nil {
		return "", err
	}
	return keep, nil
}

func (f backupFile) restore(src *os.Root, previous string, out io.Writer) (string, error) {
	if err := f.check(src); err != nil {
		return "", fmt.Errorf("the copy in the backup can't be used: %w", withoutName(err))
	}
	if err := makeParent(f.Path); err != nil {
		return "", fmt.Errorf("could not make its folder: %w", err)
	}
	dst, name, err := openParent(f.Path)
	if err != nil {
		return "", err
	}
	defer dst.Close()
	if matchesCopy(src, f, dst, name) {
		if f.Mode.IsDir() {
			return "", openUp(dst, name)
		}
		return "", errors.Join(f.setOwner(dst, name), f.setMode(dst, name, false))
	}
	tmp := fmt.Sprintf(".devex-%d.tmp", time.Now().UnixNano())
	if err := f.stage(src, dst, tmp); err != nil {
		return "", err
	}
	defer func() { _ = dst.Remove(tmp) }()
	var ownerErr error
	if !f.Mode.IsDir() {
		ownerErr = f.setOwner(dst, tmp)
		if err := f.setMode(dst, tmp, true); err != nil {
			return "", errors.Join(ownerErr, err)
		}
	}
	keep, err := f.keepExisting(dst, name, previous)
	if err != nil {
		return "", err
	}
	if err := dst.Rename(tmp, name); err != nil {
		if keep != "" {
			err = errors.Join(err, dst.Rename(keep, name))
		}
		return "", err
	}
	if keep != "" {
		keep = filepath.Join(filepath.Dir(f.Path), keep)
		fmt.Fprintf(out, "  Kept the previous %s at %s\n", f.Path, keep)
	}
	return keep, ownerErr
}

func (b *BackupEntry) restoreFiles(ctx context.Context, src *os.Root, files []backupFile, out io.Writer) error {
	var failures []error
	restored := map[string]int{}
	var dirs []backupFile
	slices.SortStableFunc(files, func(a, b backupFile) int { return len(a.Path) - len(b.Path) })
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			failures = append(failures, fmt.Errorf("%s and the files after it were not restored: %w", file.Path, err))
			break
		}
		i := slices.IndexFunc(b.Record.Files, func(r configfiles.File) bool { return r.Destination == file.Path })
		var previous string
		if i >= 0 {
			previous = b.Record.Files[i].Backup
		}
		kept, err := file.restore(src, previous, out)
		switch {
		case err != nil:
			failures = append(failures, nameError(file.Path, err))
		case file.Mode.IsDir():
			dirs = append(dirs, file)
		default:
			restored[file.Kind]++
		}
		if i >= 0 && kept != "" && previous == "" {
			b.Record.Files[i].Backup = kept
		}
	}
	for _, dir := range slices.Backward(dirs) {
		if err := dir.finishDirectory(); err != nil {
			failures = append(failures, nameError(dir.Path, err))
		}
	}
	for _, kind := range []string{configKind, dataKind} {
		if n := restored[kind]; n > 0 {
			fmt.Fprintf(out, "  ✅ Restored %s files: %d\n", kind, n)
		}
	}
	return errors.Join(failures...)
}

func (b *BackupEntry) restoreRecord(src *os.Root) error {
	var records []configfiles.File
	for _, record := range b.Record.Files {
		i := slices.IndexFunc(b.Files, func(f backupFile) bool { return f.Kind == configKind && f.Path == record.Destination })
		if i < 0 || b.Files[i].check(src) != nil {
			continue
		}
		dst, name, err := openParent(record.Destination)
		if err != nil {
			continue
		}
		same := matchesCopy(src, b.Files[i], dst, name)
		_ = dst.Close()
		if !same {
			continue
		}
		if record.Backup != "" {
			if _, err := backupSourceInfo(record.Backup); missingPath(err) {
				record.Backup = ""
			}
		}
		records = append(records, record)
	}
	return configfiles.RestoreRecord(b.AppName, records)
}

// Earlier backups kept only base names. A missing or ambiguous destination
// must leave the copy in place for the user to recover by hand.
func (b *BackupEntry) legacyFiles(src *os.Root, kind string, paths []string, dry bool, out io.Writer) error {
	meta, err := src.ReadFile(backupInfo)
	if err != nil && (!dry || !errors.Is(err, fs.ErrNotExist)) {
		return err
	}
	copies, err := fs.ReadDir(src.FS(), kind)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	declared := map[string][]string{}
	for _, path := range paths {
		base := filepath.Base(path)
		declared[base] = append(declared[base], path)
	}
	// A copy can stand for every declared path with its name. When more than one
	// can, placeLegacy reports it.
	possible := 0
	for _, entry := range copies {
		possible += max(1, len(declared[entry.Name()]))
	}
	if legacyCount(string(meta), kind) > possible {
		dir := filepath.Join(b.BackupPath, kind)
		var names []string
		for _, entry := range copies {
			names = append(names, entry.Name())
		}
		return fmt.Errorf("%s: more %s files were recorded than remain, one copy may have overwritten another (remaining copies: %s)", dir, kind, strings.Join(names, ", "))
	}
	var failures []error
	for _, copy := range copies {
		rel := filepath.Join(kind, copy.Name())
		if err := b.placeLegacy(src, kind, rel, declared[copy.Name()], out); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", filepath.Join(b.BackupPath, rel), err))
		}
	}
	return errors.Join(failures...)
}

func legacyCount(meta, kind string) int {
	for line := range strings.Lines(meta) {
		count, ok := strings.CutPrefix(strings.ToLower(line), kind+" files: ")
		if ok {
			n, _, _ := strings.Cut(count, " ")
			value, _ := strconv.Atoi(n)
			return value
		}
	}
	return 0
}

func (b *BackupEntry) placeLegacy(src *os.Root, kind, rel string, paths []string, out io.Writer) error {
	switch len(paths) {
	case 0:
		return errors.New("no declared path has this name")
	case 1:
	default:
		return fmt.Errorf("more than one declared path has this name: %s", strings.Join(paths, ", "))
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	path := paths[0]
	local, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(local) || local == "." {
		return fmt.Errorf("%s is outside the home and the owner was not recorded", path)
	}
	uid, gid, err := legacyOwner()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "  Original path not recorded for %s, using %s\n", rel, path)
	info, err := src.Lstat(rel)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return b.addLegacyFile(src, kind, rel, path, uid, gid, info)
	}
	return fs.WalkDir(src.FS(), filepath.ToSlash(rel), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		copyPath := filepath.FromSlash(name)
		sub, err := filepath.Rel(rel, copyPath)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return b.addLegacyFile(src, kind, copyPath, filepath.Join(path, sub), uid, gid, info)
	})
}

func (b *BackupEntry) addLegacyFile(src *os.Root, kind, copyPath, path string, uid, gid int, info fs.FileInfo) error {
	f := backupFile{Kind: kind, Copy: copyPath, Path: path, Mode: info.Mode(), Modified: info.ModTime(), UID: uid, GID: gid}
	if f.Mode&fs.ModeSymlink != 0 {
		target, err := src.Readlink(copyPath)
		if err != nil {
			return err
		}
		f.Link = target
	}
	b.Files = append(b.Files, f)
	return nil
}

func legacyOwner() (int, int, error) {
	user, err := homeowner.InvokingUser()
	if user == nil || err != nil {
		return os.Geteuid(), os.Getegid(), err
	}
	uid, uidErr := strconv.Atoi(user.UID)
	gid, gidErr := strconv.Atoi(user.GID)
	return uid, gid, errors.Join(uidErr, gidErr)
}
