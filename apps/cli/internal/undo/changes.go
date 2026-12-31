package undo

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

const (
	// maxNamedFiles limits how many files a message names.
	maxNamedFiles = 10

	configurationLockFile = ".configuration.lock"
)

// FileChange is what an operation did to one file: the checksums from before
// and after it, or "" where the file didn't exist.
type FileChange struct {
	backup.File
	Before string `json:"before,omitempty" yaml:"before,omitempty"`
	After  string `json:"after,omitempty" yaml:"after,omitempty"`
}

// changesFiles reports whether undoing operation means putting back the files
// it changed. Their backups hold all parts, and undo touches no other file.
func changesFiles(operation string) bool {
	return operation == "add" || operation == "remove" || operation == "init"
}

// canChange reports whether operation can have changed file. A file that the
// user edited while it ran isn't its change.
func canChange(operation string, file backup.File) bool {
	return operation == "init" || file.Part != backup.PartSettings && strings.HasPrefix(file.Path, "applications")
}

// LockConfiguration keeps other devex commands from changing the configuration
// until release is called, so that no command records the changes of another as
// its own. Without a state directory there are no records to protect.
func (um *UndoManager) LockConfiguration() (release func(), err error) {
	dir := filepath.Dir(um.historyFile)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return func() {}, nil //nolint:nilerr // recording the operation reports it
	}
	path := filepath.Join(dir, configurationLockFile)
	release, err = filelock.Wait(path, lockTimeout)
	switch {
	case errors.Is(err, filelock.ErrHeld):
		return nil, fmt.Errorf("another devex command is still changing the configuration after %s (it holds %q), so nothing was changed", lockTimeout, path)
	case err != nil:
		return func() {}, nil //nolint:nilerr // as above
	}
	return release, nil
}

// changesSince lists the files that operation changed since a backup.
func (um *UndoManager) changesSince(operation, backupID string) ([]FileChange, error) {
	before, err := um.backupManager.BackupChecksums(backupID)
	if err != nil {
		return nil, err
	}
	after, err := um.backupManager.Checksums(backup.EveryPart())
	if err != nil {
		return nil, err
	}
	files := maps.Clone(before)
	maps.Copy(files, after)
	var changes []FileChange
	for file := range files {
		if before[file] != after[file] && canChange(operation, file) {
			changes = append(changes, FileChange{File: file, Before: before[file], After: after[file]})
		}
	}
	slices.SortFunc(changes, func(a, b FileChange) int {
		return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.Path, b.Path))
	})
	return changes, nil
}

// undoChanges puts back the files that op changed. It refuses to if one of
// them has been changed again, because that would lose the later change.
func (um *UndoManager) undoChanges(op *UndoOperation, result *UndoResult) error {
	release, err := um.LockConfiguration()
	if err != nil {
		return err
	}
	defer release()
	current, err := um.backupManager.Checksums(backup.EveryPart())
	if err != nil {
		return fmt.Errorf("failed to read the configuration: %w", err)
	}
	stored, err := um.backupManager.BackupChecksums(op.BackupID)
	if err != nil {
		return fmt.Errorf("nothing was undone: %w", err)
	}
	var restore, remove, changed []backup.File
	for _, change := range op.Changes {
		switch now := current[change.File]; {
		case now == "" && change.Before != "" && um.onDisk(change.File):
			changed = append(changed, change.File)
		case now == change.Before: // nothing to put back
		case now != change.After:
			changed = append(changed, change.File)
		case change.Before == "":
			remove = append(remove, change.File)
		case stored[change.File] != change.Before:
			return fmt.Errorf("nothing was undone, because backup %s no longer holds %s as it was before %q", op.BackupID, change.Path, op.Description)
		default:
			restore = append(restore, change.File)
		}
	}
	if len(changed) > 0 {
		return fmt.Errorf("nothing was undone, because these files have changed since and undo would lose that:%s\nbackup %s holds the files from before %q", um.fileList("", changed), op.BackupID, op.Description)
	}
	if len(restore)+len(remove) == 0 {
		result.Message = fmt.Sprintf("Nothing to put back for %q: its files are already as they were before", op.Description)
		return nil
	}

	// The files that undo replaces or removes must be in a backup.
	safety, err := um.backupManager.CreateBackup(preUndoBackup(op, backup.EveryPart()))
	if err != nil {
		return fmt.Errorf("failed to create pre-undo backup, so nothing was undone: %w", err)
	}
	result.NewBackupID = safety.ID
	if err := um.backupManager.RestoreFiles(op.BackupID, safety.ID, restore, remove); err != nil {
		return fmt.Errorf("failed to undo %q: %w", op.Description, err)
	}
	result.RestoredFrom = "backup"
	result.Message = fmt.Sprintf("Undid %q with backup %s%s%s", op.Description, op.BackupID, um.fileList("Put back", restore), um.fileList("Removed", remove))
	return nil
}

// onDisk reports whether something is at the path of file. The checksums miss
// a file whose name differs only in case, which Windows and macOS would open.
func (um *UndoManager) onDisk(file backup.File) bool {
	dir, err := um.backupManager.PartDir(file.Part)
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(dir, filepath.FromSlash(file.Path)))
	return err == nil
}

func preUndoBackup(op *UndoOperation, parts []backup.Part) backup.BackupOptions {
	return backup.BackupOptions{
		Description: fmt.Sprintf("Pre-undo backup for operation: %s", op.Description),
		Type:        "pre-undo",
		Tags:        []string{"undo", "safety"},
		Compress:    true,
		Parts:       parts,
	}
}

// fileList returns one line for each file, or nothing without any.
func (um *UndoManager) fileList(verb string, files []backup.File) string {
	var list strings.Builder
	for i, file := range files {
		if i == maxNamedFiles {
			fmt.Fprintf(&list, "\n  and %d more", len(files)-i)
			break
		}
		path := file.Path
		if dir, err := um.backupManager.PartDir(file.Part); err == nil {
			path = filepath.Join(dir, filepath.FromSlash(file.Path))
		}
		fmt.Fprintf(&list, "\n  %s", strings.TrimSpace(verb+" "+path))
	}
	return list.String()
}
