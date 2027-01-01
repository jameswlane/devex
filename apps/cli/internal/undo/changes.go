package undo

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

const (
	// maxNamedFiles limits how many files a message names.
	maxNamedFiles = 10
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
	return operation == "choices" || operation == "add-choices" || operation == "add" || operation == "remove" || operation == "init"
}

// canChange reports whether operation can have changed file. A file that the
// user edited while it ran isn't its change.
func canChange(operation string, file backup.File) bool {
	settings := file.Part == backup.PartSettings
	application := !settings && strings.HasPrefix(file.Path, "applications")
	switch operation {
	case "init":
		return true
	case "choices":
		return settings
	case "add-choices":
		return settings || application
	default:
		return application
	}
}

// LockConfiguration keeps other devex commands from changing the configuration
// until release is called, so that no command records the changes of another as
// its own. Without a state directory there are no records to protect.
func (um *UndoManager) LockConfiguration() (release func(), err error) {
	return version.LockConfiguration(um.baseDir, lockTimeout)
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

// RollbackFiles restores a failed change before releasing the configuration
// lock, including when updating the operation's history failed.
func (um *UndoManager) RollbackFiles(op UndoOperation) error {
	changes, err := um.changesSince(op.Operation, op.BackupID)
	if err != nil {
		return err
	}
	op.Changes = changes
	if err := um.undoChanges(&op, &UndoResult{}); err != nil {
		return err
	}
	return um.markOperationUndone(op.ID)
}

// undoChanges puts back the files that op changed. The caller holds the
// configuration lock.
func (um *UndoManager) undoChanges(op *UndoOperation, result *UndoResult) error {
	restore, remove, err := um.planChanges(op)
	if err != nil {
		return err
	}
	if len(restore)+len(remove) == 0 {
		result.Message = nothingToPutBack(op)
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

func nothingToPutBack(op *UndoOperation) string {
	return fmt.Sprintf("Nothing to put back for %q: its files are already as they were before", op.Description)
}

// planChanges lists the files to put back and to remove. It refuses to undo op
// if one of its files has been changed again, because that would lose the later
// change.
func (um *UndoManager) planChanges(op *UndoOperation) (restore, remove []backup.File, err error) {
	current, err := um.backupManager.Checksums(backup.EveryPart())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read the configuration: %w", err)
	}
	stored, err := um.backupManager.BackupChecksums(op.BackupID)
	if err != nil {
		return nil, nil, fmt.Errorf("nothing was undone: %w", err)
	}
	var changed []backup.File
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
			return nil, nil, fmt.Errorf("nothing was undone, because backup %s no longer holds %s as it was before %q", op.BackupID, change.Path, op.Description)
		default:
			restore = append(restore, change.File)
		}
	}
	if len(changed) > 0 {
		return nil, nil, fmt.Errorf("nothing was undone, because these files have changed since and undo would lose that:%s\nbackup %s holds the files from before %q", um.fileList("", changed), op.BackupID, op.Description)
	}
	return restore, remove, nil
}

// Preview says what UndoOperation would do. It changes nothing, and fails where
// UndoOperation would refuse.
func (um *UndoManager) Preview(operationID string) (string, error) {
	op, err := um.findUndoable(operationID)
	if err != nil {
		return "", err
	}
	summary := fmt.Sprintf("Would undo %q", op.Description)
	switch {
	case op.Operation == setupundo.Operation:
		changes, err := setupundo.Decode(op.Metadata[setupundo.MetadataKey])
		if err != nil {
			return "", err
		}
		for _, change := range changes {
			summary += "\n  Restore " + cmp.Or(change.Description, change.Path, change.Kind)
		}
	case op.Operation == configApply:
		changes, err := um.previewConfigApply(op)
		if err != nil {
			return "", err
		}
		for _, change := range changes {
			summary += "\n  " + change
		}
	case customundo.Handles(op.Operation):
		change, err := customundo.Decode(op.Metadata[customundo.MetadataKey])
		if err != nil {
			return "", err
		}
		if err := change.Check(); err != nil {
			return "", fmt.Errorf("can't undo the change of template %s: %w", change.ID, err)
		}
		summary += "\n  Put back template " + change.ID + " in " + filepath.Join(change.CustomDir, change.Dir)
	case changesFiles(op.Operation):
		restore, remove, err := um.planChanges(op)
		if err != nil {
			return "", err
		}
		if len(restore)+len(remove) == 0 {
			return nothingToPutBack(op), nil
		}
		summary += " with backup " + op.BackupID + um.fileList("Put back", restore) + um.fileList("Remove", remove)
	default:
		if _, err := um.backupManager.PreviewRestore(op.BackupID); err == nil {
			return summary + ": restore backup " + op.BackupID, nil
		} else if op.VersionFrom == "" {
			return "", fmt.Errorf("can't restore backup, and no version is available: %w", err)
		}
		if _, err := um.versionManager.PreviewRollback(op.VersionFrom); err != nil {
			return "", err
		}
		summary += ": restore version " + op.VersionFrom
	}
	return summary, nil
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
