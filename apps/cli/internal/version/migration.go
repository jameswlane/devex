package version

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

const scriptIssue = "DevEx doesn't run scripts in migrations"

func (vm *VersionManager) MigrateTo(target string) error {
	release, err := vm.lockChanges()
	if err != nil {
		return err
	}
	defer release()
	current, path, err := vm.planMigration(target)
	if err != nil {
		return err
	}
	history, err := vm.GetHistory()
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	bm := backup.NewBackupManager(vm.baseDir)
	safety, err := bm.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Pre-migration backup (from %s to %s)", current.Version, target),
		Type:        "pre-migration",
		Tags:        []string{"migration", "backup"},
		Compress:    true,
		Parts:       backup.EveryPart(),
	})
	if err != nil {
		return fmt.Errorf("failed to create pre-migration backup, so nothing was changed: %w", err)
	}
	var changes migrationChanges
	if err = changes.apply(vm, bm, history, path); err == nil {
		return nil
	}
	return changes.revert(bm, safety.ID, err)
}

// planMigration returns the current version and the migrations from it to target.
func (vm *VersionManager) planMigration(target string) (*VersionInfo, []*Migration, error) {
	current, err := vm.GetCurrentVersion()
	if err != nil {
		return nil, nil, fmt.Errorf("nothing was changed: %w", err)
	}
	path, err := vm.findMigrationPath(current.Version, target)
	if err != nil {
		return nil, nil, fmt.Errorf("nothing was changed: %w", err)
	}
	if len(path) == 0 {
		return nil, nil, fmt.Errorf("already at version %s", target)
	}
	for _, m := range path {
		if m.Script != "" {
			return nil, nil, fmt.Errorf("%s, so nothing was changed", scriptIssue)
		}
	}
	return current, path, nil
}

// PreviewMigration returns the migrations MigrateTo would apply and the files
// they would change. It makes the edits in memory, so it fails where they would.
func (vm *VersionManager) PreviewMigration(target string) ([]*Migration, []string, error) {
	_, path, err := vm.planMigration(target)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(vm.configDir)
	if err != nil {
		return nil, nil, fmt.Errorf("nothing was changed: %w", err)
	}
	defer root.Close()
	changes := migrationChanges{preview: map[string]*yaml.Node{}}
	for _, m := range path {
		if err := changes.applyStep(root, m); err != nil {
			return nil, nil, fmt.Errorf("nothing was changed: failed to migrate from %s to %s: %w", m.FromVersion, m.ToVersion, err)
		}
	}
	var files []string
	for _, name := range slices.Sorted(maps.Keys(changes.preview)) {
		files = append(files, filepath.Join(vm.configDir, name))
	}
	return path, files, nil
}

func (c *migrationChanges) revert(bm *backup.BackupManager, id string, cause error) error {
	kept := errors.Is(cause, errHistoryKept)
	for _, snapshot := range c.backups {
		if !kept {
			_ = bm.DeleteBackup(snapshot)
		}
	}
	if len(c.touched) > 0 {
		if undo := putBack(bm, id, matchFiles(bm, c.touched)); undo != nil {
			return fmt.Errorf("%w, restoring the files also failed: %w. The originals are in backup %s", cause, undo, id)
		}
	}
	if kept {
		return fmt.Errorf("the files are as they were before, but the version history is not: %w", cause)
	}
	return fmt.Errorf("nothing was changed: %w", cause)
}

type migrationChanges struct {
	touched []backup.File
	backups []string
	// preview holds the edited files of a dry run, which writes none.
	preview map[string]*yaml.Node
}

func (c *migrationChanges) apply(vm *VersionManager, bm *backup.BackupManager, history *VersionHistory, path []*Migration) error {
	root, err := os.OpenRoot(vm.configDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, m := range path {
		if err := c.applyStep(root, m); err != nil {
			return fmt.Errorf("failed to migrate from %s to %s: %w", m.FromVersion, m.ToVersion, err)
		}
		info, err := vm.record(bm, history, m.ToVersion, m.Description, nil)
		if err != nil {
			return err
		}
		c.backups = append(c.backups, info.BackupID)
	}
	return vm.saveState(history)
}

func (c *migrationChanges) applyStep(root *os.Root, m *Migration) error {
	edits := map[string]*yaml.Node{}
	names := make([]string, 0, len(m.Changes))
	for _, change := range m.Changes {
		name, keys, ok := strings.Cut(change.Path, ":")
		if !ok || !filepath.IsLocal(name) || strings.Contains(keys, ":") {
			return fmt.Errorf("invalid change path: %s", change.Path)
		}
		name = filepath.Clean(filepath.FromSlash(name + ".yaml"))
		doc := edits[name]
		if doc == nil && c.preview[name] != nil {
			doc = c.preview[name]
			edits[name] = doc
		}
		if doc == nil {
			err := withConfigFile(root, name, func(folder *os.Root, file string) error {
				var readErr error
				doc, readErr = readMapping(folder, file)
				return readErr
			})
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			edits[name] = doc
			names = append(names, name)
		}
		if err := change.edit(doc.Content[0], keys); err != nil {
			return fmt.Errorf("failed to apply change at %s: %w", change.Path, err)
		}
	}
	if c.preview != nil {
		maps.Copy(c.preview, edits)
		return nil
	}
	return c.writeFiles(root, names, edits)
}

func (c *migrationChanges) writeFiles(root *os.Root, names []string, edits map[string]*yaml.Node) error {
	for _, name := range names {
		data, err := yaml.Marshal(edits[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0750); err != nil {
			return err
		}
		c.touched = append(c.touched, backup.File{Part: backup.PartUser, Path: filepath.ToSlash(name)})
		if err := withConfigFile(root, name, func(folder *os.Root, file string) error {
			return folder.WriteFile(file, data, 0600)
		}); err != nil {
			return err
		}
	}
	return nil
}

// Only the final file may point outside the configuration, as when the
// user keeps it in a dotfiles repository. RestoreFiles follows the same link.
func withConfigFile(root *os.Root, name string, apply func(*os.Root, string) error) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return apply(root, name)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return apply(root, name)
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root.Name(), name))
	if err != nil {
		return fmt.Errorf("cannot follow link %s: %w", name, err)
	}
	folder, err := os.OpenRoot(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer folder.Close()
	return apply(folder, filepath.Base(target))
}
