package version

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
)

type RollbackResult struct {
	Version                 string
	BackupID                string
	Restored, Removed, Kept []backup.File
}

func (vm *VersionManager) RollbackToVersion(target string) (*RollbackResult, error) {
	release, err := lockConfiguration(vm.baseDir, lockTimeout, false)
	if err != nil {
		return nil, err
	}
	defer release()
	return vm.RollbackLocked(target)
}

// RollbackLocked is RollbackToVersion for a caller that already holds the
// configuration lock.
func (vm *VersionManager) RollbackLocked(target string) (*RollbackResult, error) {
	release, err := vm.lockHistory()
	if err != nil {
		return nil, err
	}
	defer release()
	bm := backup.NewBackupManager(vm.baseDir)
	plan, info, older, err := vm.planRollback(bm, target)
	if err != nil {
		return nil, err
	}
	target = plan.Version
	if err := plan.apply(bm, info.BackupID); err != nil {
		return nil, err
	}
	info.Version = target
	if err := vm.saveState(&VersionHistory{Current: info, Previous: older}); err != nil {
		if plan.BackupID == "" {
			return nil, err
		}
		if undo := putBack(bm, plan.BackupID, matchFiles(bm, slices.Concat(plan.Restored, plan.Removed))); undo != nil {
			return nil, fmt.Errorf("%w, restoring the files from backup %s also failed: %w", err, plan.BackupID, undo)
		}
		return nil, fmt.Errorf("%w, the files from before the rollback were put back", err)
	}
	return plan, nil
}

// PreviewRollback returns what RollbackToVersion would do, and changes nothing.
func (vm *VersionManager) PreviewRollback(target string) (*RollbackResult, error) {
	plan, _, _, err := vm.planRollback(backup.NewBackupManager(vm.baseDir), target)
	return plan, err
}

// planRollback also returns the target version and the ones older than it.
func (vm *VersionManager) planRollback(bm *backup.BackupManager, target string) (*RollbackResult, *VersionInfo, []*VersionInfo, error) {
	versions, err := vm.ListVersions()
	if err != nil {
		return nil, nil, nil, err
	}
	target = canonical(target)
	index := slices.IndexFunc(versions, func(v *VersionInfo) bool { return canonical(v.Version) == target })
	if index < 0 {
		return nil, nil, nil, fmt.Errorf("version %s not found in history. Use 'devex config version list' to see available versions", target)
	}
	plan, err := planRollback(bm, versions[index], versions[:index])
	if err != nil {
		return nil, nil, nil, fmt.Errorf("nothing was rolled back: %w", err)
	}
	return plan, versions[index], versions[index+1:], nil
}

func planRollback(bm *backup.BackupManager, info *VersionInfo, newer []*VersionInfo) (*RollbackResult, error) {
	if info.BackupID == "" {
		return nil, fmt.Errorf("version %s has no backup", info.Version)
	}
	metadata, err := bm.GetBackup(info.BackupID)
	if err != nil {
		return nil, err
	}
	defaults, err := bm.PartDir(backup.PartDefaults)
	separate := err == nil && defaults != bm.ConfigDir()
	if separate && !metadata.Holds(backup.PartDefaults) {
		return nil, fmt.Errorf("version %s was made by an older version of DevEx that kept no copy of the applications, so they can't be restored. 'devex config backup restore %s' restores only the user configuration of that version", info.Version, info.BackupID)
	}
	stored, err := bm.BackupChecksums(info.BackupID)
	if err != nil {
		return nil, err
	}
	current, err := bm.Checksums(backup.EveryPart())
	if err != nil {
		return nil, err
	}
	result := &RollbackResult{Version: canonical(info.Version)}
	for file, hash := range stored {
		if inScope(file) && current[file] != hash {
			result.Restored = append(result.Restored, file)
		}
	}
	result.findExtras(bm, current, stored, newer, separate)
	for _, files := range [][]backup.File{result.Restored, result.Removed, result.Kept} {
		slices.SortFunc(files, func(a, b backup.File) int { return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.Path, b.Path)) })
	}
	return result, nil
}

func inScope(file backup.File) bool {
	return !strings.HasPrefix(file.Path, MigrationsDir+"/") && !strings.HasPrefix(file.Path, "templates/custom/")
}

func (r *RollbackResult) findExtras(bm *backup.BackupManager, current, stored map[backup.File]string, newer []*VersionInfo, separate bool) {
	shipped := shippedFiles(bm, separate)
	candidates := map[backup.File]bool{}
	for file, hash := range current {
		if !inScope(file) || includesFile(bm, stored, file) {
			continue
		}
		if shipped[file] == hash {
			r.Removed = append(r.Removed, file)
		} else {
			candidates[file] = true
		}
	}
	r.findRecorded(bm, candidates, newer)
	for file := range candidates {
		r.Kept = append(r.Kept, file)
	}
}

func (r *RollbackResult) findRecorded(bm *backup.BackupManager, candidates map[backup.File]bool, newer []*VersionInfo) {
	for _, info := range newer {
		if len(candidates) == 0 {
			break
		}
		known, err := bm.BackupChecksums(info.BackupID)
		if err != nil {
			continue
		}
		for file := range candidates {
			if known[file] != "" {
				r.Removed = append(r.Removed, file)
				delete(candidates, file)
			}
		}
	}
}

// A missing or damaged manifest is no evidence that a file can be removed.
func shippedFiles(bm *backup.BackupManager, separate bool) map[backup.File]string {
	part := backup.PartUser
	if separate {
		part = backup.PartDefaults
	}
	dir, err := bm.PartDir(part)
	if err != nil {
		return nil
	}
	data, err := fs.ReadFile(os.DirFS(dir), config.ShippedManifestFile)
	var manifest struct{ Files map[string]string }
	if err != nil || json.Unmarshal(data, &manifest) != nil {
		return nil
	}
	sums := map[backup.File]string{}
	for name, hash := range manifest.Files {
		sums[backup.File{Part: part, Path: name}] = hash
	}
	return sums
}

func (r *RollbackResult) apply(bm *backup.BackupManager, id string) error {
	if len(r.Restored)+len(r.Removed) == 0 {
		return nil
	}
	safety, err := bm.CreateBackup(backup.BackupOptions{
		Type:        "pre-rollback",
		Description: "Before rollback to " + r.Version,
		Compress:    true,
		Parts:       backup.EveryPart(),
	})
	if err != nil {
		return fmt.Errorf("failed to create pre-rollback backup, so nothing was rolled back: %w", err)
	}
	r.BackupID = safety.ID
	return bm.RestoreFiles(id, safety.ID, r.Restored, r.Removed)
}

// A restore may write through an existing entry whose spelling differs.
// Removing that entry afterward would delete the file we just restored.
func includesFile[V any](bm *backup.BackupManager, files map[backup.File]V, file backup.File) bool {
	if _, ok := files[file]; ok {
		return true
	}
	for other := range files {
		if other.Part == file.Part && strings.EqualFold(other.Path, file.Path) && sameFile(bm, file, other) {
			return true
		}
	}
	return false
}

func sameFile(bm *backup.BackupManager, a, b backup.File) bool {
	dir, err := bm.PartDir(a.Part)
	if err != nil {
		return false
	}
	root := os.DirFS(dir)
	first, err := fs.Stat(root, a.Path)
	if err != nil {
		return false
	}
	second, err := fs.Stat(root, b.Path)
	return err == nil && os.SameFile(first, second)
}

func matchFiles(bm *backup.BackupManager, files []backup.File) func(backup.File) bool {
	touched := map[backup.File]bool{}
	for _, file := range files {
		touched[file] = true
	}
	return func(file backup.File) bool { return includesFile(bm, touched, file) }
}

// putBack limits recovery to files the command could have changed.
func putBack(bm *backup.BackupManager, id string, touched func(backup.File) bool) error {
	before, err := bm.BackupChecksums(id)
	if err != nil {
		return err
	}
	current, err := bm.Checksums(backup.EveryPart())
	if err != nil {
		return err
	}
	var restore, remove []backup.File
	for file, hash := range before {
		if current[file] != hash && touched(file) {
			restore = append(restore, file)
		}
	}
	for file := range current {
		if touched(file) && !includesFile(bm, before, file) {
			remove = append(remove, file)
		}
	}
	return bm.RestoreFiles(id, id, restore, remove)
}
