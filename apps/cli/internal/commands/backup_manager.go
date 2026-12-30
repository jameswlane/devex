package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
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

// BackupEntry represents a backup entry
type BackupEntry struct {
	AppName      string    `json:"app_name"`
	BackupPath   string    `json:"backup_path"`
	CreatedAt    time.Time `json:"created_at"`
	PackageInfo  string    `json:"package_info"`
	ConfigFiles  []string  `json:"config_files"`
	DataFiles    []string  `json:"data_files"`
	Dependencies []string  `json:"dependencies"`
	Services     []string  `json:"services"`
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
	name := app.Name + "_" + now.Format("20060102_150405")
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid backup folder %q", name)
	}
	path := filepath.Join(bm.backupDir, name)
	if err := homeowner.MkdirAll(bm.backupDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create the backups folder: %w", err)
	}
	parent, err := os.OpenRoot(bm.backupDir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if err := parent.Mkdir(name, 0700); err != nil {
		return nil, fmt.Errorf("failed to create the backup folder %w", nameError(path, err))
	}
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
	if err := backup.copyFiles(ctx, dst, app); err != nil {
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

// openParent opens the folder path is in and returns path's name there. Under
// sudo, root must not follow the invoking user's links out of their home.
func openParent(path string) (*os.Root, string, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	user, err := homeowner.InvokingUser()
	if err != nil {
		return nil, "", err
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, "", err
	}
	if rel, err := filepath.Rel(home, dir); user == nil || err != nil || !filepath.IsLocal(rel) {
		parent, err := os.OpenRoot(dir)
		return parent, base, err
	}
	// os.Root refuses absolute links, even ones that stay in the home.
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return nil, "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	parent, err := root.OpenRoot(rel)
	return parent, base, err
}

// nameError says which file err is about: os.Root names only the last part.
func nameError(path string, err error) error {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	} else if errors.As(err, &linkErr) {
		err = linkErr.Err
	}
	return fmt.Errorf("%s: %w", path, err)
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

func (b *BackupEntry) copyFiles(ctx context.Context, dst *os.Root, app *types.AppConfig) error {
	record, err := configfiles.ReadResult(app.Name)
	configs, data, pathErr := backupPaths(app, record)
	return errors.Join(err, pathErr,
		b.copyPaths(ctx, dst, "config", configs, &b.ConfigFiles),
		b.copyPaths(ctx, dst, "data", data, &b.DataFiles))
}

func (b *BackupEntry) copyPaths(ctx context.Context, dst *os.Root, kind string, paths []string, saved *[]string) error {
	if err := dst.Mkdir(kind, 0700); err != nil {
		return err
	}
	var failures []error
	for _, path := range paths {
		info, err := backupSourceInfo(path)
		if missingPath(err) {
			continue
		}
		if err != nil {
			err = nameError(path, err)
		} else {
			err = b.copyPath(ctx, dst, kind, path, info)
		}
		if err != nil {
			failures = append(failures, err)
		} else if info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) == 0 {
			*saved = append(*saved, path)
		}
	}
	return errors.Join(failures...)
}

func (b *BackupEntry) copyPath(ctx context.Context, dst *os.Root, kind, path string, info fs.FileInfo) error {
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
	return copyTree(ctx, parent, name, path, dst, filepath.Join(kind, name), info)
}

// copyTree copies name in src, whose full path is path. Its errors name every
// file that could not be copied.
func copyTree(ctx context.Context, src *os.Root, name, path string, dst *os.Root, copyPath string, info fs.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return nameError(path, err)
	}
	if info.IsDir() {
		if err := copyChildren(ctx, src, name, path, dst, copyPath); err != nil {
			return err
		}
	} else if info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 {
		fmt.Printf("  Not in the backup: %s, a socket or pipe without content\n", path)
		return nil
	} else if err := copyFile(src, name, dst, copyPath, info); err != nil {
		return nameError(path, err)
	}
	if err := copyAttributes(dst, copyPath, info); err != nil {
		return nameError(path, err)
	}
	return nil
}

func copyFile(src *os.Root, name string, dst *os.Root, copyPath string, info fs.FileInfo) error {
	switch {
	case info.Mode().IsRegular():
		return copyRegular(src, name, dst, copyPath)
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := src.Readlink(name)
		if err != nil {
			return err
		}
		return dst.Symlink(target, copyPath)
	}
	return fmt.Errorf("unsupported file type %s", info.Mode())
}

func copyAttributes(dst *os.Root, copyPath string, info fs.FileInfo) error {
	if uid, gid, ok := homeowner.Owner(info); ok && os.Geteuid() == 0 {
		if err := dst.Lchown(copyPath, uid, gid); err != nil {
			return err
		}
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil
	}
	return errors.Join(dst.Chmod(copyPath, info.Mode()), dst.Chtimes(copyPath, info.ModTime(), info.ModTime()))
}

func copyChildren(ctx context.Context, src *os.Root, name, path string, dst *os.Root, copyPath string) error {
	if err := dst.Mkdir(copyPath, 0700); err != nil {
		return nameError(path, err)
	}
	children, err := fs.ReadDir(src.FS(), filepath.ToSlash(name))
	if err != nil {
		return nameError(path, err)
	}
	var failures []error
	for _, child := range children {
		childPath := filepath.Join(path, child.Name())
		info, err := src.Lstat(filepath.Join(name, child.Name()))
		if err != nil {
			failures = append(failures, nameError(childPath, err))
			continue
		}
		failures = append(failures, copyTree(ctx, src, filepath.Join(name, child.Name()), childPath, dst, filepath.Join(copyPath, child.Name()), info))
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
	return errors.Join(err, out.Close())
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

	return dst.WriteFile("backup_info.txt", []byte(content), 0600)
}

// ListBackups lists all available backups
func (bm *BackupManager) ListBackups() ([]BackupEntry, error) {
	// This is a simplified implementation
	// In production, this would query the database
	entries, err := os.ReadDir(bm.backupDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BackupEntry{}, nil
		}
		return nil, fmt.Errorf("failed to read backup directory: %w", err)
	}

	var backups []BackupEntry
	for _, entry := range entries {
		if entry.IsDir() {
			// Parse directory name to extract app name and timestamp
			parts := strings.Split(entry.Name(), "_")
			if len(parts) >= 2 {
				appName := strings.Join(parts[:len(parts)-2], "_")
				if appName == "" && len(parts) >= 3 {
					appName = parts[0]
				}

				backupPath := filepath.Join(bm.backupDir, entry.Name())
				info, err := entry.Info()
				if err != nil {
					continue
				}

				backup := BackupEntry{
					AppName:    appName,
					BackupPath: backupPath,
					CreatedAt:  info.ModTime(),
				}
				backups = append(backups, backup)
			}
		}
	}

	return backups, nil
}

// RestoreBackup restores an application from backup
func (bm *BackupManager) RestoreBackup(ctx context.Context, backupPath string) error {
	log.Info("Restoring backup from path", "path", backupPath)

	// Check if backup directory exists
	if _, err := os.Stat(backupPath); os.IsNotExist(err) {
		return fmt.Errorf("backup directory does not exist: %s", backupPath)
	}

	// Read backup metadata
	metadataPath := filepath.Join(backupPath, "backup_info.txt")
	if _, err := os.Stat(metadataPath); err != nil {
		return fmt.Errorf("backup metadata not found: %w", err)
	}

	// Restore config files
	configDir := filepath.Join(backupPath, "config")
	if _, err := os.Stat(configDir); err == nil {
		if err := bm.restoreDirectory(ctx, configDir, "config"); err != nil {
			log.Warn("Failed to restore config files", "error", err)
		}
	}

	// Restore data files
	dataDir := filepath.Join(backupPath, "data")
	if _, err := os.Stat(dataDir); err == nil {
		if err := bm.restoreDirectory(ctx, dataDir, "data"); err != nil {
			log.Warn("Failed to restore data files", "error", err)
		}
	}

	log.Info("Backup restored successfully", "path", backupPath)
	return nil
}

// restoreDirectory restores files from a backup directory
func (bm *BackupManager) restoreDirectory(ctx context.Context, backupDir, dirType string) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return fmt.Errorf("failed to read backup directory: %w", err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(backupDir, entry.Name())

		var dstPath string
		if dirType == "config" {
			// Restore to home directory or appropriate config location
			homeDir, err := devexHomeDir()
			if err != nil {
				continue
			}
			dstPath = filepath.Join(homeDir, entry.Name())
		} else {
			// For data files, we'd need more sophisticated logic
			// This is simplified for the demo
			continue
		}

		// Copy file back
		cmd := exec.CommandContext(ctx, "cp", "-rp", srcPath, dstPath)
		if err := cmd.Run(); err != nil {
			log.Warn("Failed to restore file", "src", srcPath, "dst", dstPath, "error", err)
		}
	}

	return nil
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
