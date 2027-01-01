package backup

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
)

const (
	MaxBackups       = 50
	BackupTimeFormat = "20060102-150405"
	MetadataFile     = ".backup-metadata.json"
	LockFile         = ".backup-metadata.lock"
	archiveSuffix    = ".tar.gz"
	// MaxFileSize, MaxTotalSize, and MaxFiles are the limits enforced on
	// compressed backups during both creation and extraction.
	MaxFileSize  = 100 * 1024 * 1024  // 100MB per file
	MaxTotalSize = 1024 * 1024 * 1024 // 1GB total
	MaxFiles     = 10000              // Maximum number of files
)

var (
	maxFileSize  int64 = MaxFileSize
	maxTotalSize int64 = MaxTotalSize
	maxFiles           = MaxFiles
	lockTimeout        = time.Minute

	errArchiveLimit = errors.New("compressed backup limit exceeded")
)

// archiveLimits tracks file count and total bytes against the compressed
// backup limits for both archive creation and extraction.
type archiveLimits struct {
	maxFileSize  int64
	maxTotalSize int64
	maxFiles     int
	totalSize    int64
	fileCount    int
}

func newArchiveLimits() archiveLimits {
	return archiveLimits{
		maxFileSize:  maxFileSize,
		maxTotalSize: maxTotalSize,
		maxFiles:     maxFiles,
	}
}

func (l *archiveLimits) add(name string, size int64) error {
	if size > l.maxFileSize {
		return fmt.Errorf("%w: file %s exceeds maximum size limit (%d bytes)", errArchiveLimit, name, l.maxFileSize)
	}
	l.totalSize += size
	if l.totalSize > l.maxTotalSize {
		return fmt.Errorf("%w: total size exceeds limit (%d bytes)", errArchiveLimit, l.maxTotalSize)
	}
	l.fileCount++
	if l.fileCount > l.maxFiles {
		return fmt.Errorf("%w: too many files in archive (limit: %d)", errArchiveLimit, l.maxFiles)
	}
	return nil
}

type BackupManager struct {
	baseDir     string
	backupsDir  string
	defaultsDir string // the folder of PartDefaults, if there is one
}

type BackupMetadata struct {
	ID          string            `json:"id" yaml:"id"`
	Timestamp   time.Time         `json:"timestamp" yaml:"timestamp"`
	Description string            `json:"description" yaml:"description"`
	Type        string            `json:"type" yaml:"type"`
	Files       []string          `json:"files" yaml:"files"`
	Size        int64             `json:"size" yaml:"size"`
	Version     string            `json:"version" yaml:"version"`
	Tags        []string          `json:"tags,omitempty" yaml:"tags,omitempty"`
	Changes     map[string]string `json:"changes,omitempty" yaml:"changes,omitempty"`
	// Folders holds the permissions of each folder with a backed-up file, by
	// its slash-separated path in the configuration ("." for the configuration
	// itself). Backups made by older versions or on Windows have none.
	Folders map[string]os.FileMode `json:"folders,omitempty" yaml:"folders,omitempty"`
	// Parts is what a backup made with BackupOptions.Parts holds; use Contents.
	Parts []StoredPart `json:"parts,omitempty" yaml:"parts,omitempty"`
}

type BackupOptions struct {
	Description string
	Type        string
	Tags        []string
	MaxBackups  int
	Compress    bool
	// RequireCompressed makes a backup fail that is too large to compress.
	// Without it, such a backup is stored uncompressed.
	RequireCompressed bool
	// Parts is what to back up. Without any, that is the user configuration.
	Parts []Part
	// Include and Exclude choose files of the user configuration.
	Include []string
	Exclude []string
}

func NewBackupManager(baseDir string) *BackupManager {
	dirs, err := devexpaths.Resolve()
	manager := &BackupManager{baseDir: baseDir, backupsDir: filepath.Join(baseDir, "backups")}
	if err == nil && (baseDir == dirs.Config || (baseDir == dirs.State && dirs.State != dirs.Data)) {
		manager.baseDir, manager.backupsDir, manager.defaultsDir = dirs.Config, dirs.Backups(), dirs.Defaults()
	}
	return manager
}

// ConfigDir is the user configuration directory a backup holds.
func (bm *BackupManager) ConfigDir() string {
	return filepath.Join(bm.baseDir, "config")
}

// HasConfiguration reports whether there are user configuration files to back up.
func (bm *BackupManager) HasConfiguration() (bool, error) {
	files, err := bm.collectFiles(bm.ConfigDir(), nil, nil)
	return len(files) > 0, err
}

// CreateBackup backs up the user configuration, or options.Parts. Without any
// files, as on a new machine, the backup is empty: it records that there was
// nothing yet.
func (bm *BackupManager) CreateBackup(options BackupOptions) (*BackupMetadata, error) {
	if err := bm.ensureBackupsDir(); err != nil {
		return nil, fmt.Errorf("failed to create backups directory: %w", err)
	}

	backupID, backupDir, err := bm.reserveBackupDir()
	if err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}
	keepBackup := false
	defer func() {
		if !keepBackup {
			if removeErr := os.RemoveAll(backupDir); removeErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to clean up backup directory %s: %v\n", backupDir, removeErr)
			}
		}
	}()

	metadata := &BackupMetadata{
		ID:          backupID,
		Timestamp:   time.Now(),
		Description: options.Description,
		Type:        options.Type,
		Version:     "1.0.0",
		Tags:        options.Tags,
	}
	parts := []Part{PartUser}
	if len(options.Parts) > 0 {
		if parts = bm.availableParts(options.Parts); len(parts) == 0 {
			return nil, fmt.Errorf("there is no folder for the configuration to back up: %v", options.Parts)
		}
	}
	for _, part := range parts {
		folders, err := bm.storePart(metadata, backupDir, part, options)
		if err != nil {
			return nil, err
		}
		if len(options.Parts) > 0 {
			metadata.Parts = append(metadata.Parts, StoredPart{Name: part, Folders: folders})
		}
		if part == PartUser {
			metadata.Folders = folders
		}
	}

	if err := bm.saveMetadata(backupDir, metadata); err != nil {
		return nil, fmt.Errorf("failed to save metadata to %s for backup %s: %w", backupDir, backupID, err)
	}

	if err := bm.registerMetadata(metadata); err != nil {
		return nil, fmt.Errorf("failed to add backup %s to the backup list: %w", backupID, err)
	}
	keepBackup = true

	if err := bm.pruneOldBackups(options.MaxBackups); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to prune old automatic backups: %v\n", err)
	}

	return metadata, nil
}

// storePart copies the files of one part into backupDir and adds them to
// metadata. It returns the permissions of their folders.
func (bm *BackupManager) storePart(metadata *BackupMetadata, backupDir string, part Part, options BackupOptions) (map[string]os.FileMode, error) {
	dir, err := bm.PartDir(part)
	if err != nil {
		return nil, err
	}
	files, err := bm.partFiles(part)
	if err != nil {
		return nil, fmt.Errorf("failed to collect files from %s: %w", dir, err)
	}
	if part == PartUser {
		files = slices.DeleteFunc(files, func(file string) bool {
			return !bm.shouldInclude(file, options.Include, options.Exclude)
		})
	}
	var folders map[string]os.FileMode
	if part != PartSettings {
		if folders, err = folderPermissions(dir, files); err != nil {
			return nil, fmt.Errorf("failed to read the folder permissions in %s: %w", dir, err)
		}
	}

	if options.Compress {
		archive := string(part) + archiveSuffix
		archivePath := filepath.Join(backupDir, archive)
		size, err := bm.createCompressedBackup(dir, archivePath, files)
		if err == nil {
			metadata.Size += size
			metadata.Files = append(metadata.Files, archive)
			return folders, nil
		}
		if !errors.Is(err, errArchiveLimit) {
			return nil, fmt.Errorf("failed to create compressed backup: %w", err)
		}
		if options.RequireCompressed {
			return nil, fmt.Errorf("%w; --compress=false makes an uncompressed backup, which has no such limit", err)
		}
		// Automatic backups must not fail their command or skip backing up
		// because of a large file; remove the partial archive and store
		// uncompressed instead.
		if removeErr := os.Remove(archivePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to remove partial archive %s: %w", archivePath, removeErr)
		}
	}
	// Uncompressed backups intentionally have no file count or size limits
	// in either direction: released versions created them without limits
	// and must still restore, and pre-restore backups are uncompressed so
	// restores keep working next to a large file.
	size, err := bm.copyFiles(dir, backupDir, string(part), files)
	if err != nil {
		return nil, err
	}
	metadata.Size += size
	for _, file := range files {
		metadata.Files = append(metadata.Files, filepath.Join(string(part), file))
	}
	return folders, nil
}

// RestoreBackup restores every part that a backup holds. With a targetDir it
// restores only the user configuration, into that folder.
func (bm *BackupManager) RestoreBackup(backupID string, targetDir string) error {
	if err := ValidateID(backupID); err != nil {
		return err
	}
	backupDir := filepath.Join(bm.backupsDir, backupID)
	if _, err := os.Stat(backupDir); os.IsNotExist(err) {
		return fmt.Errorf("backup %s not found in directory %s", backupID, bm.backupsDir)
	}

	metadata, err := bm.loadMetadata(backupDir)
	if err != nil {
		return fmt.Errorf("failed to load backup metadata for %s from %s: %w", backupID, backupDir, err)
	}

	parts := metadata.Contents()
	targets := map[Part]string{}
	if targetDir != "" {
		if !metadata.Holds(PartUser) {
			return noUserConfiguration(backupID)
		}
		targets[PartUser] = targetDir
	} else {
		for _, part := range parts {
			if targets[part.Name], err = bm.PartDir(part.Name); err != nil {
				return fmt.Errorf("can't restore backup %s: %w", backupID, err)
			}
		}
	}
	userDir, onlyUser := targets[PartUser]
	onlyUser = onlyUser && len(targets) == 1

	// On a machine without a configuration yet (a backup pulled onto a fresh
	// machine) there is nothing to snapshot.
	if onlyUser && !pathExists(bm.ConfigDir()) && !pathExists(userDir) {
		return restoreFresh(userDir, func(dir string) error {
			return bm.restoreParts(backupDir, parts, map[Part]string{PartUser: dir})
		})
	}

	// Snapshot the current configuration so a failed restore can be undone.
	snapshot := BackupOptions{
		Description: fmt.Sprintf("Pre-restore backup (restoring from %s)", backupID),
		Type:        "pre-restore",
		Tags:        []string{"auto", "pre-restore"},
	}
	if !onlyUser {
		snapshot.Parts = EveryPart()
	}
	currentBackup, err := bm.CreateBackup(snapshot)
	if err != nil {
		return fmt.Errorf("failed to create pre-restore backup before restoring %s: %w", backupID, err)
	}
	if err := bm.restoreParts(backupDir, parts, targets); err != nil {
		// Put the old configuration back once directly, without calling
		// RestoreBackup again (which would make another pre-restore backup and
		// loop forever when the target cannot be written).
		preRestoreDir := filepath.Join(bm.backupsDir, currentBackup.ID)
		if rollbackErr := bm.restoreParts(preRestoreDir, currentBackup.Contents(), targets); rollbackErr != nil {
			return fmt.Errorf("%w; restoring the previous configuration also failed (%w); the configuration from before the restore is kept in backup %s", err, rollbackErr, currentBackup.ID)
		}
		return fmt.Errorf("%w; every file from before was put back from backup %s", err, currentBackup.ID)
	}

	return nil
}

func noUserConfiguration(id string) error {
	return fmt.Errorf("backup %s doesn't hold the user configuration", id)
}

// restoreFolder writes the files and folder permissions of one part into
// folder. If that fails, the files and folders it added are removed and the
// folders that were there get back their permissions.
func (bm *BackupManager) restoreFolder(backupDir string, part StoredPart, folder *restoreTarget) error {
	before, err := bm.prepareFolders(folder, part.Folders)
	if err != nil {
		err = fmt.Errorf("failed to restore folders: %w", err)
	} else if err = bm.unpack(backupDir, part, folder); err == nil {
		if err = setFolderPermissions(folder.Root, part.Folders); err != nil {
			err = fmt.Errorf("failed to restore folder permissions: %w", err)
		}
	}
	if err != nil {
		return errors.Join(err, folder.removeAdded(), setFolderPermissions(folder.Root, before))
	}
	return nil
}

// ExtractBackup writes the user configuration in a backup into dir. Unlike
// RestoreBackup it leaves the configuration alone and takes no snapshot of it.
func (bm *BackupManager) ExtractBackup(id, dir string) error {
	backupDir, metadata, err := bm.open(id)
	if err != nil {
		return err
	}
	for _, part := range metadata.Contents() {
		if part.Name != PartUser {
			continue
		}
		folder, err := openFolder(dir)
		if err != nil {
			return fmt.Errorf("failed to open %s: %w", dir, err)
		}
		defer folder.Close()
		return bm.unpack(backupDir, part, folder)
	}
	return noUserConfiguration(id)
}

// restoreTarget is the folder a backup is unpacked into. It remembers what
// that adds.
type restoreTarget struct {
	*os.Root
	added   []string        // each folder before what is in it
	only    map[string]bool // the files to unpack, or nil for all
	written map[string]bool // the unpacked files
}

// openFolder opens dir, creating it if needed, so that everything done
// through it stays below dir, whatever names a backup holds.
func openFolder(dir string) (*restoreTarget, error) {
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &restoreTarget{Root: root}, nil
}

// MkdirAll creates name and the folders above it, and remembers those that
// weren't there.
func (t *restoreTarget) MkdirAll(name string, mode os.FileMode) error {
	name = filepath.Clean(name)
	if name == "." {
		return nil
	}
	if err := t.MkdirAll(filepath.Dir(name), mode); err != nil {
		return err
	}
	if err := t.Mkdir(name, mode); err == nil {
		t.added = append(t.added, name)
		return nil
	}
	return t.Root.MkdirAll(name, mode) // fails unless the folder is there
}

// addFile creates and remembers name if it isn't there yet. Creating it here
// makes sure that removeAdded never removes a file of another program.
func (t *restoreTarget) addFile(name string) error {
	file, err := t.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	t.added = append(t.added, name)
	return file.Close()
}

// writeFile unpacks one file, unless it isn't one of the wanted ones.
func (t *restoreTarget) writeFile(name string, content io.Reader, info os.FileInfo) error {
	if t.only != nil && !t.only[name] {
		return nil
	}
	if err := t.MkdirAll(filepath.Dir(name), 0750); err != nil {
		return err
	}
	if err := t.addFile(name); err != nil {
		return err
	}
	if err := writeBackupFile(t.Root, name, content, info); err != nil {
		return err
	}
	if t.written == nil {
		t.written = map[string]bool{}
	}
	t.written[name] = true
	return nil
}

// removeAdded removes what a failed restore added. A folder in which another
// program has put something in the meantime stays.
func (t *restoreTarget) removeAdded() error {
	var failed error
	for _, name := range slices.Backward(t.added) {
		info, err := t.Lstat(name)
		if err != nil {
			continue // another program removed it
		}
		err = t.Remove(name)
		if errors.Is(err, os.ErrPermission) {
			// The folder may already have its final permissions.
			err = errors.Join(chmodFolder(t.Root, filepath.Dir(name), 0700), t.Remove(name))
		}
		if err != nil && !info.IsDir() {
			failed = errors.Join(failed, fmt.Errorf("failed to remove a file the restore added: %w", err))
		}
	}
	t.added = nil
	return failed
}

// unpack writes the files of one part stored in backupDir into folder.
func (bm *BackupManager) unpack(backupDir string, part StoredPart, folder *restoreTarget) error {
	stored, compressed, err := bm.findStored(backupDir, part)
	switch {
	case err != nil:
		return fmt.Errorf("failed to restore files: %w", err)
	case stored == "":
		return nil
	case compressed:
		if err := extractCompressedBackup(stored, folder); err != nil {
			return fmt.Errorf("failed to extract backup: %w", err)
		}
		return nil
	}
	if err := bm.copyDirectory(stored, folder); err != nil {
		return fmt.Errorf("failed to restore files: %w", err)
	}
	return nil
}

// findStored returns the archive or the folder in which a backup keeps a part.
// It returns neither if the backup was made uncompressed when there were no
// such files yet, and fails if a file is missing.
func (bm *BackupManager) findStored(backupDir string, part StoredPart) (path string, compressed bool, err error) {
	path = filepath.Join(backupDir, part.storedName())
	if pathExists(path + archiveSuffix) {
		return path + archiveSuffix, true, nil
	}
	metadata, err := bm.loadMetadata(backupDir)
	if err != nil {
		return "", false, err
	}
	for _, file := range metadata.Files {
		file = filepath.ToSlash(file)
		stored := file == part.storedName()+archiveSuffix || strings.HasPrefix(file, part.storedName()+"/")
		if stored && !pathExists(filepath.Join(backupDir, filepath.FromSlash(file))) {
			return "", false, fmt.Errorf("%s is missing: %w", filepath.Join(backupDir, filepath.FromSlash(file)), os.ErrNotExist)
		}
	}
	if !pathExists(path) {
		path = ""
	}
	return path, false, nil
}

// beforeFreshRestore runs once a restore has found no configuration to
// snapshot. Tests replace it to create the target as another process would.
var beforeFreshRestore = func(targetDir string) {}

// restoreFresh restores into targetDir, which did not exist when checked.
// The files go into a staging directory this restore creates beside the
// target, which is published only if nothing has appeared at the target in
// the meantime. A failure removes only the staging directory, never anything
// another process put at the target.
func restoreFresh(targetDir string, restoreInto func(string) error) error {
	beforeFreshRestore(targetDir)
	parent := filepath.Dir(targetDir)
	if err := os.MkdirAll(parent, 0750); err != nil {
		return fmt.Errorf("failed to create %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(targetDir)+".restore-*")
	if err != nil {
		return fmt.Errorf("failed to create a restore directory in %s: %w", parent, err)
	}
	defer removeStaging(staging)
	if err := openStaging(staging); err != nil {
		return err
	}
	if err := restoreInto(staging); err != nil {
		return err
	}
	if err := renameNoReplace(staging, targetDir); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s was created while the backup was being restored, so it was left unchanged; run the restore again to snapshot and replace it", targetDir)
		}
		return fmt.Errorf("failed to move the restored configuration into %s: %w", targetDir, err)
	}
	return nil
}

// openStaging gives the staging directory the permissions of a new
// configuration folder, for backups that hold none.
func openStaging(staging string) error {
	folder, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer folder.Close()
	return chmodFolder(folder, ".", 0750)
}

// removeStaging removes what a failed restore left. A restored folder can be
// read-only, so the owner first gets access to all of them.
func removeStaging(staging string) {
	if folder, err := os.OpenRoot(staging); err == nil {
		_ = fs.WalkDir(folder.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = chmodFolder(folder, name, 0700)
			}
			return nil
		})
		_ = folder.Close()
	}
	_ = os.RemoveAll(staging)
}

// pathExists reports whether path exists; a dangling symlink counts.
func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return !os.IsNotExist(err)
}

func (bm *BackupManager) ListBackups(filter string, limit int) ([]*BackupMetadata, error) {
	allBackups, err := bm.readIndex()
	if errors.Is(err, os.ErrNotExist) {
		// A command that replaces a damaged list moves it away first, so wait
		// for that one. Without a backups folder there is nothing to lock.
		release, lockErr := bm.lockIndex()
		if errors.Is(lockErr, filelock.ErrHeld) {
			return nil, lockErr
		}
		if lockErr == nil {
			allBackups, err = bm.readIndex()
			release()
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return []*BackupMetadata{}, nil
	}
	if err != nil {
		return nil, err
	}

	var filtered []*BackupMetadata
	for _, backup := range allBackups {
		if filter == "" || bm.matchesFilter(backup, filter) {
			filtered = append(filtered, backup)
		}
	}

	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Timestamp.After(filtered[j].Timestamp)
	})

	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}

	return filtered, nil
}

func (bm *BackupManager) GetBackup(backupID string) (*BackupMetadata, error) {
	if err := ValidateID(backupID); err != nil {
		return nil, err
	}
	backupDir := filepath.Join(bm.backupsDir, backupID)
	return bm.loadMetadata(backupDir)
}

// DeleteBackup deletes the files of a backup and its entry in the backup
// index. An entry whose files are already gone is removed too. If the index
// can be neither read nor rebuilt, nothing is deleted.
func (bm *BackupManager) DeleteBackup(backupID string) error {
	// Do not create the backups folder when it does not exist yet.
	if _, err := os.Stat(bm.backupsDir); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup %s not found in directory %s", backupID, bm.backupsDir)
	}
	release, err := bm.lockIndex()
	if err != nil {
		return fmt.Errorf("backup %s was not deleted: %w", backupID, err)
	}
	defer release()
	return bm.deleteBackupLocked(backupID)
}

// deleteBackupLocked is DeleteBackup for a caller that holds the lock. The ID
// can also come from the backup list, so it is checked here.
func (bm *BackupManager) deleteBackupLocked(backupID string) error {
	if err := ValidateID(backupID); err != nil {
		return err
	}
	backupDir := filepath.Join(bm.backupsDir, backupID)
	onDisk, hasIndex, remaining, unusable, err := bm.planDelete(backupID)
	if err != nil {
		return err
	}

	if onDisk {
		if err := os.RemoveAll(backupDir); err != nil {
			return fmt.Errorf("failed to delete backup %s from %s, so what is left of it stays in the list: %w", backupID, backupDir, err)
		}
	}
	if !hasIndex {
		return nil
	}
	if err := bm.writeIndex(remaining, unusable); err != nil {
		if unusable != nil {
			return fmt.Errorf("the files of backup %s are deleted, but the backup list still can't be used; the next backup you create or delete rebuilds it: %w", backupID, err)
		}
		return fmt.Errorf("the files of backup %s are deleted, but the backup list was not updated and may still show it; delete it again to remove the entry: %w", backupID, err)
	}
	return nil
}

// planDelete finds what deleting a backup removes: its folder, its entry in the
// backup list, or both. It fails if there is neither.
func (bm *BackupManager) planDelete(backupID string) (onDisk, hasIndex bool, remaining []*BackupMetadata, unusable, err error) {
	if onDisk, err = bm.hasFolder(backupID); err != nil {
		return false, false, nil, nil, fmt.Errorf("backup %s was not deleted: %w", backupID, err)
	}
	var listed []*BackupMetadata
	if hasIndex = pathExists(bm.indexPath()); hasIndex {
		if listed, unusable, err = bm.loadIndex(); err != nil {
			return false, false, nil, nil, fmt.Errorf("backup %s was not deleted: %w", backupID, err)
		}
	}
	remaining = withoutBackup(listed, backupID)
	if len(remaining) == len(listed) && (!onDisk || !bm.isOwnFolder(backupID)) {
		return false, false, nil, nil, fmt.Errorf("backup %s not found in directory %s", backupID, bm.backupsDir)
	}
	return onDisk, hasIndex, remaining, unusable, nil
}

// PreviewDelete returns the folder that DeleteBackup would delete. It changes
// nothing, and fails where DeleteBackup would find nothing to delete.
func (bm *BackupManager) PreviewDelete(backupID string) (string, error) {
	if err := ValidateID(backupID); err != nil {
		return "", err
	}
	if _, _, _, _, err := bm.planDelete(backupID); err != nil {
		return "", err
	}
	return filepath.Join(bm.backupsDir, backupID), nil
}

// PreviewRestore returns the paths of the files that RestoreBackup would add or
// replace, sorted. It changes nothing.
func (bm *BackupManager) PreviewRestore(backupID string) ([]string, error) {
	stored, err := bm.BackupChecksums(backupID)
	if err != nil {
		return nil, err
	}
	current, err := bm.Checksums(EveryPart())
	if err != nil {
		return nil, err
	}
	var paths []string
	for file, sum := range stored {
		dir, err := bm.PartDir(file.Part)
		if err != nil {
			return nil, fmt.Errorf("can't restore backup %s: %w", backupID, err)
		}
		if current[file] != sum {
			paths = append(paths, filepath.Join(dir, filepath.FromSlash(file.Path)))
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// hasFolder reports whether the backups folder has an entry spelled exactly
// like id. macOS and Windows would also open one spelled in another case.
func (bm *BackupManager) hasFolder(id string) (bool, error) {
	entries, err := os.ReadDir(bm.backupsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return entry.Name() == id }), nil
}

// ownID matches the IDs DevEx gives new backups.
var ownID = regexp.MustCompile(`^backup-\d{8}-\d{6}(-\d+)?$`)

// isOwnFolder reports whether a folder that is not in the backup list is a
// configuration backup, or what is left of one. Others can be beside them:
// uninstall keeps its backups here too.
func (bm *BackupManager) isOwnFolder(id string) bool {
	if ownID.MatchString(id) {
		return true
	}
	metadata, err := bm.loadMetadata(filepath.Join(bm.backupsDir, id))
	return err == nil && metadata.ID == id
}

// CompareBackups compares the files in two backups by content. Files of a part
// that only one of them holds are not compared: that backup was never meant to
// have them.
func (bm *BackupManager) CompareBackups(id1, id2 string) (*BackupComparison, error) {
	backup1, err := bm.GetBackup(id1)
	if err != nil {
		return nil, fmt.Errorf("failed to get backup %s: %w", id1, err)
	}
	backup2, err := bm.GetBackup(id2)
	if err != nil {
		return nil, fmt.Errorf("failed to get backup %s: %w", id2, err)
	}
	files1, err := bm.BackupChecksums(id1)
	if err != nil {
		return nil, err
	}
	files2, err := bm.BackupChecksums(id2)
	if err != nil {
		return nil, err
	}

	comparison := &BackupComparison{Backup1: backup1, Backup2: backup2}
	for _, part := range EveryPart() {
		if backup1.Holds(part) != backup2.Holds(part) {
			place, err := bm.partPlace(part)
			if err != nil {
				return nil, err
			}
			comparison.NotCompared = append(comparison.NotCompared, place)
			continue
		}
		for file, sum := range files1 {
			if file.Part != part {
				continue
			}
			switch other, both := files2[file]; {
			case !both:
				comparison.RemovedFiles = append(comparison.RemovedFiles, bm.fileName(file))
			case other != sum:
				comparison.ModifiedFiles = append(comparison.ModifiedFiles, bm.fileName(file))
			}
		}
		for file := range files2 {
			if _, both := files1[file]; !both && file.Part == part {
				comparison.AddedFiles = append(comparison.AddedFiles, bm.fileName(file))
			}
		}
	}
	slices.Sort(comparison.AddedFiles)
	slices.Sort(comparison.RemovedFiles)
	slices.Sort(comparison.ModifiedFiles)
	return comparison, nil
}

// fileName names a file by its path in the user configuration, or by its full
// path if it is elsewhere.
func (bm *BackupManager) fileName(file File) string {
	name := filepath.FromSlash(file.Path)
	if dir, err := bm.PartDir(file.Part); err == nil && file.Part != PartUser {
		return filepath.Join(dir, name)
	}
	return name
}

// partPlace returns the folder or the file that a part consists of.
func (bm *BackupManager) partPlace(part Part) (string, error) {
	dir, err := bm.PartDir(part)
	if part == PartSettings {
		dir = filepath.Join(dir, settingsFile)
	}
	return dir, err
}

func (bm *BackupManager) ensureBackupsDir() error {
	return homeowner.MkdirAll(bm.backupsDir, 0750)
}

// now is the clock backup IDs are taken from; tests replace it.
var now = time.Now

// reserveBackupDir creates the directory for a new backup and returns its ID.
// os.Mkdir fails on an existing entry, so callers creating backups in the same
// second, even in other processes, each get their own ID.
func (bm *BackupManager) reserveBackupDir() (string, string, error) {
	base := fmt.Sprintf("backup-%s", now().Format(BackupTimeFormat))
	candidate := base
	for i := 1; ; i++ {
		dir := filepath.Join(bm.backupsDir, candidate)
		err := os.Mkdir(dir, 0750)
		if err == nil {
			return candidate, dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", "", err
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

// collectFiles lists the files below dir, or none when dir does not exist.
func (bm *BackupManager) collectFiles(dir string, include, exclude []string) ([]string, error) {
	var files []string
	if !pathExists(dir) {
		return files, nil
	}

	err := walkFiles(dir, func(name string) {
		if bm.shouldInclude(name, include, exclude) {
			files = append(files, name)
		}
	})

	return files, err
}

func (bm *BackupManager) shouldInclude(path string, include, exclude []string) bool {
	if len(include) > 0 {
		included := false
		for _, pattern := range include {
			if matched, _ := filepath.Match(pattern, path); matched {
				included = true
				break
			}
		}
		if !included {
			return false
		}
	}

	for _, pattern := range exclude {
		if matched, _ := filepath.Match(pattern, path); matched {
			return false
		}
	}

	return true
}

// createArchive opens a new archive. It holds private files too, so only the
// owner may read it. Tests replace it to inject a failed write.
var createArchive = func(path string) (io.WriteCloser, error) {
	folder, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	return createPrivateFile(folder, filepath.Base(path))
}

func (bm *BackupManager) createCompressedBackup(sourceDir, archivePath string, files []string) (int64, error) {
	file, err := createArchive(archivePath)
	if err != nil {
		return 0, err
	}
	gzWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzWriter)

	totalSize, err := bm.addFilesToTar(tarWriter, sourceDir, files)

	// Closing writes the end of the archive, and all of a small one, so a full
	// disk may show only here.
	for _, closer := range []io.Closer{tarWriter, gzWriter, file} {
		if closeErr := closer.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return 0, err
	}
	return totalSize, nil
}

func (bm *BackupManager) addFilesToTar(tarWriter *tar.Writer, sourceDir string, files []string) (int64, error) {
	limits := newArchiveLimits()
	for _, filePath := range files {
		fullPath := filepath.Join(sourceDir, filePath)
		if err := bm.addToTar(tarWriter, fullPath, filePath, &limits); err != nil {
			return 0, err
		}
	}
	return limits.totalSize, nil
}

func (bm *BackupManager) addToTar(tw *tar.Writer, sourcePath, archivePath string, limits *archiveLimits) error {
	file, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}

	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}

	header.Name = archivePath
	if runtime.GOOS == "windows" {
		header.Mode &^= 0022 // Windows reports 0666 for every writable file
	}

	if err := limits.add(header.Name, header.Size); err != nil {
		return err
	}

	if err := tw.WriteHeader(header); err != nil {
		return err
	}

	_, err = io.Copy(tw, file)
	return err
}

func extractCompressedBackup(archivePath string, folder *restoreTarget) error {
	return readArchive(archivePath, func(header *tar.Header, name string, content io.Reader) error {
		switch {
		case header.Typeflag == tar.TypeDir && folder.only == nil:
			return folder.MkdirAll(name, 0750)
		case header.Typeflag == tar.TypeReg:
			return folder.writeFile(name, content, header.FileInfo())
		}
		return nil
	})
}

// validatePath ensures the path is safe for extraction
func validatePath(path string) error {
	cleanPath := filepath.Clean(path)

	// Check for absolute paths
	if filepath.IsAbs(cleanPath) {
		return fmt.Errorf("absolute paths not allowed: %s", path)
	}

	// A name may contain two dots, only a ".." component leaves the target.
	if !filepath.IsLocal(cleanPath) {
		return fmt.Errorf("path traversal attempt detected: %s", path)
	}

	return nil
}

// copyFiles copies files from dir into the folder name of a new uncompressed
// backup and returns their size.
func (bm *BackupManager) copyFiles(dir, backupDir, name string, files []string) (int64, error) {
	folder, err := os.OpenRoot(backupDir)
	if err != nil {
		return 0, err
	}
	defer folder.Close()

	var totalSize int64
	for _, file := range files {
		src := filepath.Join(dir, file)
		if err := bm.copyFile(src, folder, filepath.Join(name, file)); err != nil {
			return 0, fmt.Errorf("failed to copy file %s: %w", file, err)
		}
		if info, err := os.Stat(src); err == nil {
			totalSize += info.Size()
		}
	}
	return totalSize, nil
}

func (bm *BackupManager) copyFile(src string, folder *os.Root, name string) error {
	if err := folder.MkdirAll(filepath.Dir(name), 0750); err != nil {
		return err
	}

	sourceFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	sourceInfo, err := sourceFile.Stat()
	if err != nil {
		return err
	}

	return writeBackupFile(folder, name, sourceFile, sourceInfo)
}

// writeFile writes content, which has the size in info, to name in folder and
// then gives the file the permissions in info, without setuid, setgid and
// sticky. Until then only the owner can read it, also when it already exists.
func writeFile(folder *os.Root, name string, content io.Reader, info os.FileInfo) error {
	existing, err := folder.Lstat(name)
	if err == nil && existing.Mode()&os.ModeSymlink != 0 {
		// The user's own link, for example into a dotfiles folder: backups hold
		// no links. The file it leads to is restored.
		target, err := filepath.EvalSymlinks(filepath.Join(folder.Name(), name))
		if err != nil {
			return err
		}
		linked, err := os.OpenRoot(filepath.Dir(target))
		if err != nil {
			return err
		}
		defer linked.Close()
		return writeFile(linked, filepath.Base(target), content, info)
	}
	if err == nil && existing.Mode().IsRegular() {
		if err := folder.Chmod(name, 0600); err != nil {
			return err
		}
	}
	file, err := createPrivateFile(folder, name)
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, content, info.Size())
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return folder.Chmod(name, info.Mode().Perm())
}

// writeBackupFile writes the files of backups and restores. Tests replace it
// to make a file fail.
var writeBackupFile = writeFile

// createPrivateFile creates or empties a file. Only its owner can read a new one.
func createPrivateFile(folder *os.Root, name string) (*os.File, error) {
	return folder.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
}

// folderPermissions returns the permissions of the folders that hold files,
// for BackupMetadata.Folders.
func folderPermissions(dir string, files []string) (map[string]os.FileMode, error) {
	if runtime.GOOS == "windows" {
		return nil, nil // Windows has no such permissions
	}
	folders := map[string]os.FileMode{}
	for _, file := range files {
		for folder := filepath.Dir(file); ; folder = filepath.Dir(folder) {
			name := filepath.ToSlash(folder)
			if _, known := folders[name]; known {
				break
			}
			info, err := os.Stat(filepath.Join(dir, folder))
			if err != nil {
				return nil, err
			}
			folders[name] = info.Mode().Perm()
			if folder == "." {
				break
			}
		}
	}
	return folders, nil
}

// prepareFolders creates the folders to restore and closes them to everyone
// who may not use them later, so nobody else can reach a private file while
// the restore runs. The owner can write to all of them until
// setFolderPermissions. It returns the permissions the existing ones had.
func (bm *BackupManager) prepareFolders(folder *restoreTarget, folders map[string]os.FileMode) (map[string]os.FileMode, error) {
	before := map[string]os.FileMode{}
	for _, key := range slices.Sorted(maps.Keys(folders)) {
		name := filepath.FromSlash(key)
		if err := validatePath(name); err != nil {
			return before, err
		}
		if info, err := folder.Stat(name); err == nil {
			before[key] = info.Mode().Perm()
		}
		if err := folder.MkdirAll(name, 0700); err != nil {
			return before, err
		}
		info, err := folder.Stat(name)
		if err != nil {
			return before, err
		}
		if err := chmodFolder(folder.Root, name, info.Mode().Perm()&folders[key]|0700); err != nil {
			return before, err
		}
	}
	return before, nil
}

// setFolderPermissions gives the restored folders their final permissions,
// the deepest first because a parent may become inaccessible.
func setFolderPermissions(folder *os.Root, folders map[string]os.FileMode) error {
	var failed error
	for _, key := range slices.Backward(slices.Sorted(maps.Keys(folders))) {
		failed = errors.Join(failed, chmodFolder(folder, filepath.FromSlash(key), folders[key].Perm()))
	}
	return failed
}

// chmodFolder changes the permissions of a folder and keeps a setgid or sticky
// bit it already has.
func chmodFolder(folder *os.Root, name string, mode os.FileMode) error {
	info, err := folder.Stat(name)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" || info.Mode().Perm() == mode {
		return nil
	}
	return folder.Chmod(name, mode|info.Mode()&(os.ModeSetgid|os.ModeSticky))
}

func (bm *BackupManager) copyDirectory(src string, folder *restoreTarget) error {
	source := os.DirFS(src)
	return fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		path := filepath.FromSlash(name)
		if entry.IsDir() {
			if folder.only != nil {
				return nil
			}
			return folder.MkdirAll(path, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a regular file, and backups hold no others", filepath.Join(src, path))
		}

		file, err := source.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		return folder.writeFile(path, file, info)
	})
}

func (bm *BackupManager) saveMetadata(backupDir string, metadata *BackupMetadata) error {
	metadataPath := filepath.Join(backupDir, "metadata.json")
	data, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(metadataPath, data, 0600)
}

func (bm *BackupManager) loadMetadata(backupDir string) (*BackupMetadata, error) {
	metadataPath := filepath.Join(backupDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return nil, err
	}

	var metadata BackupMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}

	return &metadata, nil
}

func (bm *BackupManager) pruneOldBackups(maxBackups int) error {
	if maxBackups <= 0 {
		maxBackups = MaxBackups
	}

	// List and delete under one lock so two processes do not prune the same
	// backup concurrently.
	release, err := bm.lockIndex()
	if err != nil {
		return err
	}
	defer release()

	backups, err := bm.readIndex()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	autoBackups := []*BackupMetadata{}
	for _, backup := range backups {
		if backup.Type == "auto" {
			autoBackups = append(autoBackups, backup)
		}
	}

	if len(autoBackups) > maxBackups {
		sort.Slice(autoBackups, func(i, j int) bool {
			return autoBackups[i].Timestamp.Before(autoBackups[j].Timestamp)
		})

		toDelete := len(autoBackups) - maxBackups
		for i := 0; i < toDelete; i++ {
			if err := bm.deleteBackupLocked(autoBackups[i].ID); err != nil {
				return err
			}
		}
	}

	return nil
}

func (bm *BackupManager) matchesFilter(backup *BackupMetadata, filter string) bool {
	filter = strings.ToLower(filter)

	if strings.Contains(strings.ToLower(backup.ID), filter) {
		return true
	}

	if strings.Contains(strings.ToLower(backup.Description), filter) {
		return true
	}

	if strings.Contains(strings.ToLower(backup.Type), filter) {
		return true
	}

	for _, tag := range backup.Tags {
		if strings.Contains(strings.ToLower(tag), filter) {
			return true
		}
	}

	return false
}

type BackupComparison struct {
	Backup1       *BackupMetadata
	Backup2       *BackupMetadata
	AddedFiles    []string
	RemovedFiles  []string
	ModifiedFiles []string
	NotCompared   []string // folders or files that only one of the backups holds
}

// ValidateID accepts a backup ID that names one entry of the backups folder on
// every platform. Windows ignores dots and spaces at the end of a name, so
// there " " is the backups folder itself, and a colon ends the name of a drive.
func ValidateID(id string) error {
	if id == "" || strings.HasPrefix(id, ".") || strings.ContainsAny(id, `/\:`) || strings.TrimRight(id, " .") != id {
		return fmt.Errorf("invalid backup id %q", id)
	}
	return nil
}

// BackupDir returns the directory of an existing backup.
func (bm *BackupManager) BackupDir(id string) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", err
	}
	dir := filepath.Join(bm.backupsDir, id)
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("backup %s not found: %w", id, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("backup %s is not a directory", id)
	}
	return dir, nil
}

// NewBackupDir returns where a backup with id would be stored, refusing an
// id that already exists.
func (bm *BackupManager) NewBackupDir(id string) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", err
	}
	dir := filepath.Join(bm.backupsDir, id)
	if _, err := os.Lstat(dir); err == nil {
		return "", fmt.Errorf("backup %s already exists locally", id)
	}
	return dir, nil
}

// ImportBackup publishes the backup unpacked in staging as backup id and
// records it in the backup index, so list, restore and retention see it as
// they see a locally created backup. staging must be on the same file system
// as the backups directory. Nothing is published unless the backup's own
// metadata names id, and the backup is removed again if it cannot be indexed.
func (bm *BackupManager) ImportBackup(id, staging string) (*BackupMetadata, error) {
	target, err := bm.NewBackupDir(id)
	if err != nil {
		return nil, err
	}
	metadata, err := bm.loadMetadata(staging)
	if err != nil {
		return nil, fmt.Errorf("backup %s has no readable metadata.json, so it is not a DevEx backup: %w", id, err)
	}
	if metadata.ID != id {
		return nil, fmt.Errorf("backup %s contains metadata for backup %q; it was not imported", id, metadata.ID)
	}
	if err := bm.ensureBackupsDir(); err != nil {
		return nil, fmt.Errorf("failed to create backups directory: %w", err)
	}
	if err := os.Rename(staging, target); err != nil {
		return nil, fmt.Errorf("store backup %s in %s: %w", id, bm.backupsDir, err)
	}
	if err := bm.registerMetadata(metadata); err != nil {
		if removeErr := os.RemoveAll(target); removeErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to remove unindexed backup %s: %v\n", target, removeErr)
		}
		return nil, fmt.Errorf("record backup %s in the backup index: %w", id, err)
	}
	return metadata, nil
}

func (bm *BackupManager) lockIndex() (func(), error) {
	path := filepath.Join(bm.backupsDir, LockFile)
	release, err := filelock.Wait(path, lockTimeout)
	if err == nil {
		return release, nil
	}
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another devex command is still updating the backup list after %s (%q is %w); nothing was changed, so run this command again when the other one has finished", lockTimeout, path, filelock.ErrHeld)
	}
	return nil, fmt.Errorf("lock backup list with %q: %w", path, err)
}

// registerMetadata adds metadata to the backup index, replacing any stale
// entry with its ID.
func (bm *BackupManager) registerMetadata(metadata *BackupMetadata) error {
	release, err := bm.lockIndex()
	if err != nil {
		return err
	}
	defer release()

	// Once its metadata.json is there, another command can list and delete it.
	if onDisk, err := bm.hasFolder(metadata.ID); err != nil || !onDisk {
		return errors.Join(errors.New("another command deleted its files"), err)
	}
	listed, unusable, err := bm.loadIndex()
	if err != nil {
		return err
	}
	return bm.writeIndex(append(withoutBackup(listed, metadata.ID), metadata), unusable)
}

func withoutBackup(backups []*BackupMetadata, id string) []*BackupMetadata {
	kept := make([]*BackupMetadata, 0, len(backups)+1)
	for _, backup := range backups {
		if backup.ID != id {
			kept = append(kept, backup)
		}
	}
	return kept
}

func (bm *BackupManager) indexPath() string {
	return filepath.Join(bm.backupsDir, MetadataFile)
}

// readIndex returns the backups the index lists. The error wraps
// os.ErrNotExist when there is no index.
func (bm *BackupManager) readIndex() ([]*BackupMetadata, error) {
	var data []byte
	err := filelock.RetryTransient(func() (err error) {
		data, err = fs.ReadFile(os.DirFS(bm.backupsDir), MetadataFile)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read metadata: %w", err)
	}
	var listed []*BackupMetadata
	if err := json.Unmarshal(data, &listed); err != nil {
		return nil, fmt.Errorf("failed to parse metadata: %w", err)
	}
	if listed == nil {
		// Older versions wrote null once the last backup was deleted. Like a
		// missing index it lists nothing, whatever is on disk.
		return nil, fmt.Errorf("the backup list is null: %w", os.ErrNotExist)
	}
	for _, backup := range listed {
		if backup == nil || backup.ID == "" {
			return nil, errors.New("failed to parse metadata: an entry has no backup ID")
		}
	}
	return listed, nil
}

// loadIndex returns the listed backups for a change to the index. When the
// index is missing, damaged or unreadable, unusable says why and the backups
// come from disk instead, so that none is lost when the index is written.
func (bm *BackupManager) loadIndex() (listed []*BackupMetadata, unusable, err error) {
	listed, unusable = bm.readIndex()
	if unusable == nil {
		return listed, nil, nil
	}
	listed, err = bm.scanBackups(!errors.Is(unusable, os.ErrNotExist))
	if err != nil {
		return nil, nil, fmt.Errorf("the backup list %s can't be used (%w) or rebuilt, and was left unchanged: %w", bm.indexPath(), unusable, err)
	}
	return listed, unusable, nil
}

// uninstallBackup matches the <app>_<date>_<time> folders in which uninstall
// keeps its own backups, beside the configuration backups.
var uninstallBackup = regexp.MustCompile(`_\d{8}_\d{6}$`)

// scanBackups returns the configuration backups on disk. It fails when the
// metadata of one can't be read, because that backup would drop out of the
// list. A folder without metadata.json was usually left by an interrupted
// backup and never listed, but if there was a list, it may have been in it.
func (bm *BackupManager) scanBackups(hadList bool) ([]*BackupMetadata, error) {
	entries, err := os.ReadDir(bm.backupsDir)
	if err != nil {
		return nil, err
	}
	var found []*BackupMetadata
	for _, entry := range entries {
		id := entry.Name()
		if ValidateID(id) != nil {
			continue // the index itself, or a pull that is still unpacking
		}
		dir := filepath.Join(bm.backupsDir, id)
		if info, err := os.Stat(dir); os.IsNotExist(err) || (err == nil && !info.IsDir()) {
			continue
		}
		metadata, err := bm.loadMetadata(dir)
		if os.IsNotExist(err) {
			if uninstallBackup.MatchString(id) {
				continue
			}
			if content, readErr := os.ReadDir(dir); !hadList || (readErr == nil && len(content) == 0) {
				fmt.Fprintf(os.Stderr, "Warning: %s has no metadata.json, so it is not in the backup list\n", dir)
				continue
			}
		}
		if err == nil && metadata.ID == "" {
			err = errors.New("it has no backup ID")
		}
		if err != nil {
			return nil, fmt.Errorf("the metadata.json of backup %s can't be used; repair it or move %s to another folder, then try again: %w", id, dir, err)
		}
		if metadata.ID != id {
			fmt.Fprintf(os.Stderr, "Warning: %s holds the metadata of backup %s, so it is not in the backup list\n", dir, metadata.ID)
			continue
		}
		found = append(found, metadata)
	}
	return found, nil
}

// writeIndexData writes the new index into its temporary file. Tests replace
// it to inject a failed write.
var writeIndexData = func(file *os.File, data []byte) error {
	_, err := file.Write(data)
	return err
}

// writeIndex replaces the backup index atomically. The new index is written
// to a temporary file beside it and renamed over the old one only once it is
// complete, so a failed write (a full disk, an I/O error) leaves the previous
// index and every backup it lists intact. unusable is why the previous index
// could not be read, if so; that file is then kept under another name.
func (bm *BackupManager) writeIndex(backups []*BackupMetadata, unusable error) error {
	data, err := json.MarshalIndent(backups, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(bm.backupsDir, MetadataFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("write backup index in %s: %w", bm.backupsDir, err)
	}
	temporary := file.Name()
	writeErr := writeIndexData(file, data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("write backup index in %s (the previous index is unchanged): %w", bm.backupsDir, err)
	}
	if unusable != nil && !errors.Is(unusable, os.ErrNotExist) {
		err = bm.replaceUnusableIndex(temporary, unusable, len(backups))
	} else {
		err = filelock.RetryTransient(func() error {
			return os.Rename(temporary, bm.indexPath())
		})
	}
	if err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("replace backup index in %s: %w", bm.backupsDir, err)
	}
	return nil
}

// replaceUnusableIndex renames the index out of the way and temporary into
// its place, or puts the index back if that fails.
func (bm *BackupManager) replaceUnusableIndex(temporary string, unusable error, count int) error {
	base := bm.indexPath() + ".damaged-" + now().Format(BackupTimeFormat)
	kept := base
	for i := 1; ; i++ {
		err := filelock.RetryTransient(func() error {
			return renameNoReplace(bm.indexPath(), kept)
		})
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("keep the unusable index as %s: %w", kept, err)
		}
		kept = fmt.Sprintf("%s-%d", base, i)
	}
	if err := filelock.RetryTransient(func() error {
		return os.Rename(temporary, bm.indexPath())
	}); err != nil {
		if undoErr := filelock.RetryTransient(func() error {
			return renameNoReplace(kept, bm.indexPath())
		}); undoErr != nil {
			return errors.Join(err, fmt.Errorf("the previous index is now %s: %w", kept, undoErr))
		}
		return err
	}
	fmt.Fprintf(os.Stderr, "Warning: the backup list could not be used (%v). It was rebuilt from the backups on disk and now has %d; the old list was kept as %s\n", unusable, count, kept)
	return nil
}
