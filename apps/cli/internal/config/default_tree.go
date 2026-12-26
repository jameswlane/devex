package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
)

// ShippedManifestFile records SHA-256 digests of unmodified shipped files
// written to a configuration directory so CLI upgrades can refresh them
// without overwriting user edits.
const ShippedManifestFile = ".devex-shipped.json"

type shippedManifest struct {
	Files map[string]string `json:"files"`
}

// WriteDefaultConfig writes missing files from the shipped canonical config tree,
// refreshes unedited copies of older shipped files tracked in the manifest, and
// preserves user-edited or legacy files.
func WriteDefaultConfig(configDir string) error {
	return writeDefaultConfig(configDir, false)
}

// OverwriteDefaultConfig replaces every shipped file in configDir with the
// current embedded version and updates the shipped manifest.
func OverwriteDefaultConfig(configDir string) error {
	return writeDefaultConfig(configDir, true)
}

type shippedChange struct {
	relPath      string
	content      []byte
	info         fs.FileInfo
	shippedHash  string
	replacesHash string // "" means new file absent on disk
}

// RefreshShippedConfig updates existing, unmodified shipped files in configDir
// whose tracked digest differs from the currently embedded content, and writes
// shipped files that are new since the manifest was recorded. Deleted tracked
// files and user-edited files are never touched.
func RefreshShippedConfig(configDir string) ([]string, error) {
	changes, manifest, planErr := planShippedRefresh(configDir)
	if len(changes) == 0 {
		return nil, planErr
	}

	var (
		updated  []string
		writeErr error
	)
	for _, change := range changes {
		target := filepath.Join(configDir, filepath.FromSlash(change.relPath))
		if change.replacesHash == "" {
			if err := homeowner.MkdirAll(filepath.Dir(target), 0750); err != nil {
				writeErr = fmt.Errorf("create config directory %s: %w", filepath.Dir(target), err)
				break
			}
		}
		if err := os.WriteFile(target, change.content, 0600); err != nil {
			writeErr = fmt.Errorf("write config file %s: %w", target, err)
			break
		}
		manifest.Files[change.relPath] = change.shippedHash
		updated = append(updated, change.relPath)
	}

	if len(updated) > 0 {
		if manifestErr := writeShippedManifest(configDir, manifest); manifestErr != nil {
			if writeErr != nil {
				return updated, writeErr
			}
			if planErr != nil {
				return updated, planErr
			}
			return updated, manifestErr
		}
	}
	if writeErr != nil {
		return updated, writeErr
	}
	if planErr != nil {
		return updated, planErr
	}
	return updated, nil
}

// PreviewShippedConfig plans the same shipped configuration refresh as
// RefreshShippedConfig and stages it in the in-memory overlay without writing
// any files to disk.
func PreviewShippedConfig(configDir string) ([]string, error) {
	changes, _, planErr := planShippedRefresh(configDir)
	if len(changes) == 0 {
		configoverlay.Set(nil)
		return nil, planErr
	}

	overlay := make(map[string]configoverlay.File, len(changes))
	updated := make([]string, 0, len(changes))
	for _, change := range changes {
		target := filepath.Join(configDir, filepath.FromSlash(change.relPath))
		overlay[target] = configoverlay.File{
			Content:      change.content,
			Info:         change.info,
			ReplacesHash: change.replacesHash,
		}
		updated = append(updated, change.relPath)
	}
	configoverlay.Set(overlay)
	return updated, planErr
}

func planShippedRefresh(configDir string) ([]shippedChange, shippedManifest, error) {
	if configDir == "" {
		return nil, shippedManifest{}, nil
	}
	info, err := os.Stat(configDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, shippedManifest{}, nil
	}
	if err != nil {
		return nil, shippedManifest{}, fmt.Errorf("inspect config directory %s: %w", configDir, err)
	}
	if !info.IsDir() {
		return nil, shippedManifest{}, nil
	}

	manifest, exists, err := readShippedManifest(configDir)
	if err != nil {
		return nil, shippedManifest{}, err
	}
	if !exists {
		return nil, shippedManifest{}, nil
	}

	var changes []shippedChange
	walkErr := fs.WalkDir(shipconfig.Files, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk embedded config %s: %w", path, walkErr)
		}
		if entry.IsDir() {
			return nil
		}

		recordedHash, tracked := manifest.Files[path]
		shipped, err := shipconfig.Files.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read embedded config %s: %w", path, err)
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect embedded config %s: %w", path, err)
		}
		shippedHash := sha256Hex(shipped)
		target := filepath.Join(configDir, filepath.FromSlash(path))
		if !tracked {
			// A shipped file the manifest has never seen is new in this CLI
			// version (refreshed files may already reference it); write it
			// once. Deleted shipped files stay tracked and are not recreated.
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				return nil
			}
			changes = append(changes, shippedChange{
				relPath:     path,
				content:     shipped,
				info:        fileInfo,
				shippedHash: shippedHash,
			})
			return nil
		}
		if recordedHash == "" {
			return nil
		}
		if shippedHash == recordedHash {
			return nil
		}

		existing, err := os.ReadFile(target)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read config file %s: %w", target, err)
		}

		if sha256Hex(existing) != recordedHash {
			return nil
		}

		changes = append(changes, shippedChange{
			relPath:      path,
			content:      shipped,
			info:         fileInfo,
			shippedHash:  shippedHash,
			replacesHash: recordedHash,
		})
		return nil
	})

	return changes, manifest, walkErr
}

func writeDefaultConfig(configDir string, force bool) error {
	manifest, _, err := readShippedManifest(configDir)
	if err != nil {
		if !force {
			return err
		}
		manifest = shippedManifest{Files: map[string]string{}}
	}

	err = fs.WalkDir(shipconfig.Files, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk embedded config %s: %w", path, walkErr)
		}
		target := filepath.Join(configDir, filepath.FromSlash(path))
		if entry.IsDir() {
			if err := homeowner.MkdirAll(target, 0750); err != nil {
				return fmt.Errorf("create config directory %s: %w", target, err)
			}
			return nil
		}

		data, err := shipconfig.Files.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read embedded config %s: %w", path, err)
		}
		shippedHash := sha256Hex(data)

		if force {
			if err := os.WriteFile(target, data, 0600); err != nil {
				return fmt.Errorf("write config file %s: %w", target, err)
			}
			manifest.Files[path] = shippedHash
			return nil
		}

		existing, err := os.ReadFile(target)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(target, data, 0600); err != nil {
				return fmt.Errorf("write config file %s: %w", target, err)
			}
			manifest.Files[path] = shippedHash
			return nil
		}
		if err != nil {
			return fmt.Errorf("read config file %s: %w", target, err)
		}

		existingHash := sha256Hex(existing)
		if existingHash == shippedHash {
			return nil
		}
		if recordedHash, ok := manifest.Files[path]; ok && existingHash == recordedHash {
			if err := os.WriteFile(target, data, 0600); err != nil {
				return fmt.Errorf("write config file %s: %w", target, err)
			}
			manifest.Files[path] = shippedHash
		}
		return nil
	})
	if err != nil {
		return err
	}

	return writeShippedManifest(configDir, manifest)
}

func readShippedManifest(configDir string) (shippedManifest, bool, error) {
	path := filepath.Join(configDir, ShippedManifestFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return shippedManifest{Files: map[string]string{}}, false, nil
	}
	if err != nil {
		return shippedManifest{}, false, fmt.Errorf("read shipped manifest %s: %w", path, err)
	}
	var manifest shippedManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return shippedManifest{}, false, fmt.Errorf("parse shipped manifest %s: %w", path, err)
	}
	if manifest.Files == nil {
		manifest.Files = map[string]string{}
	}
	return manifest, true, nil
}

func writeShippedManifest(configDir string, manifest shippedManifest) error {
	if manifest.Files == nil {
		manifest.Files = map[string]string{}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal shipped manifest: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(configDir, ".devex-shipped-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp shipped manifest: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp shipped manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp shipped manifest: %w", err)
	}

	target := filepath.Join(configDir, ShippedManifestFile)
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename shipped manifest: %w", err)
	}
	cleanup = false
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isShippedConfigFile(relative string) bool {
	info, err := fs.Stat(shipconfig.Files, filepath.ToSlash(relative))
	return err == nil && !info.IsDir()
}

// StageConfigTier copies the files listed by ConfigurationFiles(src) into dst.
// A missing src directory is treated as empty. When overwriteShipped is true,
// files present in the embedded shipped configuration tree are not read from src;
// dst gets the embedded versions, as OverwriteDefaultConfig would leave src.
func StageConfigTier(ctx context.Context, src, dst string, overwriteShipped bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, err := ConfigurationFiles(src)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return stageConfigFiles(ctx, src, dst, files, overwriteShipped)
}

func stageConfigFiles(ctx context.Context, src, dst string, files []string, overwriteShipped bool) error {
	for _, relative := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		relSlash := filepath.ToSlash(relative)
		if overwriteShipped && isShippedConfigFile(relSlash) {
			continue
		}
		relNative := filepath.FromSlash(relSlash)
		content, err := os.ReadFile(filepath.Join(src, relNative)) // #nosec G304 -- relative paths are enumerated by ConfigurationFiles from fixed configuration roots
		if err != nil {
			return err
		}
		target := filepath.Join(dst, relNative)
		if err := os.MkdirAll(filepath.Dir(target), 0750); err != nil {
			return err
		}
		if err := os.WriteFile(target, content, 0600); err != nil { // #nosec G703 -- relative paths are enumerated by ConfigurationFiles from fixed configuration roots
			return err
		}
	}
	if overwriteShipped {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := OverwriteDefaultConfig(dst); err != nil {
			return err
		}
	}
	return nil
}

// stageSymlinks recreates symlinks from src in the staged tree dst, so the
// loader reads or ignores them as it would in src. Shipped files must already be
// staged: a link of the same name as a shipped file is left out, because the
// overwrite replaces its content. os.Root keeps every step inside dst.
func stageSymlinks(src, dst string, links []string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, relative := range links {
		if info, err := root.Lstat(relative); err == nil {
			if !info.IsDir() {
				continue
			}
			if err := root.RemoveAll(relative); err != nil {
				return err
			}
		}
		target, err := stagedLinkTarget(src, dst, relative)
		if err != nil {
			return err
		}
		if err := root.MkdirAll(filepath.Dir(relative), 0750); err != nil {
			return err
		}
		// Not root.Symlink: Windows can't open the absolute links it creates.
		// root.MkdirAll has just refused any parent that leads out of dst.
		if err := os.Symlink(target, filepath.Join(dst, relative)); err != nil {
			return err
		}
	}
	return nil
}

// stagedLinkTarget returns the staged copy of what a link in src points at,
// which may be a repaired shipped file, or else the link itself.
func stagedLinkTarget(src, dst, relative string) (string, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	link := filepath.Join(src, relative)
	target, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	if inTree, err := filepath.Rel(src, target); err == nil && filepath.IsLocal(inTree) {
		staged := filepath.Join(dst, inTree)
		if _, err := os.Stat(staged); err == nil {
			return staged, nil
		}
	}
	return link, nil
}

// LoadSettingsForOverwrite loads effective configuration as it would look after
// OverwriteDefaultConfig replaces shipped files in the default tier. The real
// configuration tree is never modified.
func LoadSettingsForOverwrite(ctx context.Context, homeDir string) (CrossPlatformSettings, error) {
	if err := ctx.Err(); err != nil {
		return CrossPlatformSettings{}, err
	}
	dirs := EffectiveConfigDirs(CrossPlatformSettings{HomeDir: homeDir})
	defaultDir := dirs[0]

	stage, err := os.MkdirTemp("", "devex-overwrite-stage-*")
	if err != nil {
		return CrossPlatformSettings{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()

	files, links, err := configurationFiles(defaultDir)
	if err != nil {
		return CrossPlatformSettings{}, err
	}
	if err := stageConfigFiles(ctx, defaultDir, stage, files, true); err != nil {
		return CrossPlatformSettings{}, rewriteStageError(err, stage, defaultDir)
	}
	// Links go in last, so no staged write can follow one into the real tree.
	if err := stageSymlinks(defaultDir, stage, links); err != nil {
		return CrossPlatformSettings{}, rewriteStageError(err, stage, defaultDir)
	}

	stagedDirs := append([]string(nil), dirs...)
	stagedDirs[0] = stage
	if len(stagedDirs) > 1 {
		if rel, relErr := filepath.Rel(defaultDir, stagedDirs[1]); relErr == nil &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			stagedDirs[1] = filepath.Join(stage, rel)
		}
	}

	settings, err := LoadConfigDirs(ctx, homeDir, stagedDirs, FileApplicationLoader{})
	if err != nil {
		return CrossPlatformSettings{}, rewriteStageError(err, stage, defaultDir)
	}
	return settings, nil
}

type rewrittenPathError struct {
	msg string
	err error
}

func (e *rewrittenPathError) Error() string { return e.msg }
func (e *rewrittenPathError) Unwrap() error { return e.err }

func rewriteStageError(err error, stage, defaultDir string) error {
	if err == nil {
		return nil
	}
	msg := strings.ReplaceAll(err.Error(), stage, defaultDir)
	if slashStage := filepath.ToSlash(stage); slashStage != stage {
		msg = strings.ReplaceAll(msg, slashStage, filepath.ToSlash(defaultDir))
	}
	if msg == err.Error() {
		return err
	}
	return &rewrittenPathError{msg: msg, err: err}
}
