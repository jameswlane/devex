package skillpacks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	skillinstall "github.com/jameswlane/devex/apps/cli/internal/agentskills/install"
)

const reasonEditedMeanwhile = "edited while the command was running; the edited copy was kept as a backup"

// publishSkill writes snap to dest and records in item what became of the copy
// it replaces, which locked describes.
func publishSkill(ctx context.Context, root *os.Root, dest skillinstall.Destination, snap *SkillSnapshot, locked InstalledSkill, item *SkillPlanItem) error {
	existing := item.Action == ActionReplace
	backupPath, err := skillinstall.StageAndPublish(ctx, root, dest, snap.FS(), existing, existing)
	if err != nil {
		return err
	}
	if !existing || item.KeepBackup {
		item.BackupPath = backupPath
		return nil
	}
	edited, err := deleteUnedited(root, movedRelative(dest, backupPath), locked)
	switch {
	case edited:
		item.KeepBackup = true
		item.BackupPath = backupPath
		item.Reason = reasonEditedMeanwhile
	case err != nil:
		item.BackupPath = backupPath
		item.Reason = fmt.Sprintf("could not delete the previous copy: %v", err)
	}
	return nil
}

// removeSkill removes the skill at dest, or keeps it as a backup when item says
// it was edited or when it no longer matches locked.
func removeSkill(root *os.Root, dest skillinstall.Destination, locked InstalledSkill, item *SkillPlanItem) error {
	backupPath, err := skillinstall.BackupExisting(root, dest)
	if err != nil {
		return err
	}
	if item.Action == ActionBackupAndRemove {
		item.BackupPath = backupPath
		return nil
	}
	moved := movedRelative(dest, backupPath)
	edited, err := deleteUnedited(root, moved, locked)
	if err != nil {
		err = fmt.Errorf("remove skill %q: %w", dest.Path(), err)
		if restoreErr := root.Rename(moved, dest.Relative); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("what is left of it is in %q: %w", backupPath, restoreErr))
		}
		return err
	}
	if edited {
		item.Action = ActionBackupAndRemove
		item.BackupPath = backupPath
		item.Reason = reasonEditedMeanwhile
	}
	return nil
}

// deleteUnedited deletes a skill directory that was moved to rel, but only when
// it still matches locked. Checking before the move is not enough: an edit made
// between that check and the move would be deleted.
func deleteUnedited(root *os.Root, rel string, locked InstalledSkill) (edited bool, err error) {
	snap, err := readSnapshotFromRoot(root, rel, locked.Skill)
	if err != nil || !snap.MatchesRecords(locked.Files) {
		return true, nil //nolint:nilerr // like CheckLocalEdits: what can't be read as installed was edited
	}
	return false, root.RemoveAll(rel)
}

// movedRelative returns where in dest's root the sibling backupPath is.
func movedRelative(dest skillinstall.Destination, backupPath string) string {
	return path.Join(path.Dir(dest.Relative), filepath.Base(backupPath))
}
