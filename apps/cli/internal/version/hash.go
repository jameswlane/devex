package version

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

func (vm *VersionManager) calculateConfigHash() (string, error) {
	bm := backup.NewBackupManager(vm.baseDir)
	h := sha256.New()
	for _, part := range backup.EveryPart() {
		dir, err := bm.PartDir(part)
		if err != nil || part == backup.PartDefaults && dir == bm.ConfigDir() {
			continue
		}
		if err := hashPart(h, dir, part); err != nil {
			return "", fmt.Errorf("failed to hash %s: %w", dir, err)
		}
	}
	empty := sha256.Sum256(nil)
	if bytes.Equal(h.Sum(nil), empty[:]) {
		return "initial", nil
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func hashPart(h hash.Hash, dir string, part backup.Part) error {
	root := os.DirFS(dir)
	if _, err := fs.Stat(root, "."); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if part == backup.PartSettings {
		const name = "config.yaml"
		if _, err := fs.Stat(root, name); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return hashFile(h, dir, part, name)
	}
	return fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == MigrationsDir || name == "backups" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			return nil
		}
		return hashFile(h, dir, part, name)
	})
}

func hashFile(h hash.Hash, dir string, part backup.Part, name string) error {
	data, err := fs.ReadFile(os.DirFS(dir), name)
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	fmt.Fprintf(h, "%s/%s\x00%x\n", part, name, sha256.Sum256(data))
	return nil
}
