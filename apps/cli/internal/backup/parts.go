package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Part is one of the places whose files a backup can hold.
type Part string

const (
	// PartUser is the user configuration: the config folder in the
	// configuration directory.
	PartUser Part = "config"
	// PartDefaults is the configuration in the data directory. init writes it,
	// and add and remove change the applications in it.
	PartDefaults Part = "defaults"
	// PartSettings is the CLI's own config.yaml, in which init saves the stack.
	PartSettings Part = "settings"

	settingsFile = "config.yaml"
	// preAdd is the type of the backups that add made of the data directory's
	// configuration alone, before backups had parts.
	preAdd = "pre-add"
)

// EveryPart returns all parts, for a backup of what a command may change.
func EveryPart() []Part { return []Part{PartUser, PartDefaults, PartSettings} }

// StoredPart is a part that a backup holds.
type StoredPart struct {
	Name Part `json:"name" yaml:"name"`
	// Folders is BackupMetadata.Folders for this part.
	Folders map[string]os.FileMode `json:"folders,omitempty" yaml:"folders,omitempty"`

	stored string // its name in the backup, if that isn't Name
}

func (p StoredPart) storedName() string {
	if p.stored != "" {
		return p.stored
	}
	return string(p.Name)
}

// File is a file of one part, by its slash-separated path in it.
type File struct {
	Part Part   `json:"part" yaml:"part"`
	Path string `json:"path" yaml:"path"`
}

// Contents returns the parts that the backup holds. Most backups, and all of
// older versions, hold only the user configuration and don't list any parts.
func (m *BackupMetadata) Contents() []StoredPart {
	switch {
	case len(m.Parts) > 0:
		return m.Parts
	case m.Type == preAdd:
		return []StoredPart{{Name: PartDefaults, Folders: m.Folders, stored: string(PartUser)}}
	}
	return []StoredPart{{Name: PartUser, Folders: m.Folders}}
}

// Holds reports whether the backup holds part.
func (m *BackupMetadata) Holds(part Part) bool {
	return slices.ContainsFunc(m.Contents(), func(p StoredPart) bool { return p.Name == part })
}

// PartDir returns the folder the files of a part are in.
func (bm *BackupManager) PartDir(part Part) (string, error) {
	switch {
	case part == PartUser:
		return bm.ConfigDir(), nil
	case part == PartSettings:
		return bm.baseDir, nil
	case part == PartDefaults && bm.defaultsDir != "":
		return bm.defaultsDir, nil
	}
	return "", fmt.Errorf("unknown backup part %q", part)
}

// availableParts drops the parts that this manager has no folder for. When both
// directories are set to one, the defaults are part of the user configuration.
func (bm *BackupManager) availableParts(parts []Part) []Part {
	var available []Part
	for _, part := range parts {
		if part == PartDefaults && bm.defaultsDir == bm.ConfigDir() {
			part = PartUser
		}
		if (part != PartDefaults || bm.defaultsDir != "") && !slices.Contains(available, part) {
			available = append(available, part)
		}
	}
	return available
}

// partFiles lists the files of a part by their path in its folder.
func (bm *BackupManager) partFiles(part Part) ([]string, error) {
	dir, err := bm.PartDir(part)
	if err != nil {
		return nil, err
	}
	if part == PartSettings {
		if info, err := os.Stat(filepath.Join(dir, settingsFile)); err != nil || !info.Mode().IsRegular() {
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
			return nil, err
		}
		return []string{settingsFile}, nil
	}
	files, err := bm.collectFiles(dir, nil, nil)
	if part == PartDefaults {
		// Older versions of remove kept their own backups in this folder.
		own := "backups" + string(filepath.Separator)
		files = slices.DeleteFunc(files, func(file string) bool { return strings.HasPrefix(file, own) })
	}
	return files, err
}

// Checksums returns the checksum of every file that parts have now.
func (bm *BackupManager) Checksums(parts []Part) (map[File]string, error) {
	sums := map[File]string{}
	for _, part := range bm.availableParts(parts) {
		files, err := bm.partFiles(part)
		if err != nil {
			return nil, err
		}
		dir, err := bm.PartDir(part)
		if err != nil {
			return nil, err
		}
		if err := checksumFiles(sums, part, dir, files); err != nil {
			return nil, err
		}
	}
	return sums, nil
}

// BackupChecksums returns the checksum of every file in a backup.
func (bm *BackupManager) BackupChecksums(id string) (map[File]string, error) {
	backupDir, metadata, err := bm.open(id)
	if err != nil {
		return nil, err
	}
	sums := map[File]string{}
	for _, part := range metadata.Contents() {
		stored, compressed, err := bm.findStored(backupDir, part)
		switch {
		case err != nil || stored == "":
		case compressed:
			err = readArchive(stored, func(header *tar.Header, name string, content io.Reader) error {
				if header.Typeflag != tar.TypeReg {
					return nil
				}
				sum, err := checksum(content, header.Size)
				sums[File{part.Name, filepath.ToSlash(name)}] = sum
				return err
			})
		default:
			var files []string
			if files, err = bm.collectFiles(stored, nil, nil); err == nil {
				err = checksumFiles(sums, part.Name, stored, files)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read backup %s: %w", id, err)
		}
	}
	return sums, nil
}

// ReadBackupFiles returns the contents of the requested files from backup id,
// or all files of every stored part when wanted is nil.
func (bm *BackupManager) ReadBackupFiles(id string, wanted map[File]bool) (map[File][]byte, error) {
	backupDir, metadata, err := bm.open(id)
	if err != nil {
		return nil, err
	}
	contents := map[File][]byte{}
	for _, part := range metadata.Contents() {
		if wanted != nil && !partHasWantedFile(part.Name, wanted) {
			continue
		}
		stored, compressed, err := bm.findStored(backupDir, part)
		switch {
		case err != nil || stored == "":
		case compressed:
			err = readArchive(stored, func(header *tar.Header, name string, content io.Reader) error {
				if header.Typeflag != tar.TypeReg {
					return nil
				}
				key := File{part.Name, filepath.ToSlash(name)}
				if wanted != nil && !wanted[key] {
					return nil
				}
				var buf bytes.Buffer
				if _, copyErr := io.CopyN(&buf, content, header.Size); copyErr != nil {
					return copyErr
				}
				contents[key] = buf.Bytes()
				return nil
			})
		default:
			var files []string
			if files, err = bm.collectFiles(stored, nil, nil); err == nil {
				source := os.DirFS(stored)
				for _, name := range files {
					slash := filepath.ToSlash(name)
					key := File{part.Name, slash}
					if wanted != nil && !wanted[key] {
						continue
					}
					data, readErr := fs.ReadFile(source, slash)
					if readErr != nil {
						err = readErr
						break
					}
					contents[key] = data
				}
			}
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read backup %s: %w", id, err)
		}
	}
	return contents, nil
}

func partHasWantedFile(part Part, wanted map[File]bool) bool {
	for file := range wanted {
		if file.Part == part {
			return true
		}
	}
	return false
}

// checksumFiles adds the checksums of files in dir. They can be links, for
// example into the user's dotfiles.
func checksumFiles(sums map[File]string, part Part, dir string, files []string) error {
	source := os.DirFS(dir)
	for _, name := range files {
		sum, err := checksumFile(source, filepath.ToSlash(name))
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", filepath.Join(dir, name), err)
		}
		sums[File{part, filepath.ToSlash(name)}] = sum
	}
	return nil
}

func checksumFile(source fs.FS, name string) (string, error) {
	file, err := source.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	return checksum(file, info.Size())
}

func checksum(content io.Reader, size int64) (string, error) {
	hash := sha256.New()
	_, err := io.CopyN(hash, content, size)
	return hex.EncodeToString(hash.Sum(nil)), err
}

// open returns the folder and the metadata of an existing backup.
func (bm *BackupManager) open(id string) (string, *BackupMetadata, error) {
	backupDir, err := bm.BackupDir(id)
	if err != nil {
		return "", nil, err
	}
	metadata, err := bm.loadMetadata(backupDir)
	if err != nil {
		return "", nil, fmt.Errorf("failed to load backup metadata for %s: %w", id, err)
	}
	return backupDir, metadata, nil
}

// readArchive calls each for every entry of an archive, with the entry's
// checked and cleaned name.
func readArchive(path string, each func(header *tar.Header, name string, content io.Reader) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()

	archive := tar.NewReader(compressed)
	limits := newArchiveLimits()
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		// Security check: prevent file traversal attacks
		if err := validatePath(header.Name); err != nil {
			return fmt.Errorf("security violation: %w", err)
		}
		// Security check: prevent decompression bomb
		if err := limits.add(header.Name, header.Size); err != nil {
			return err
		}
		if err := each(header, filepath.Clean(header.Name), archive); err != nil {
			return err
		}
	}
}

// restoreParts restores each part of a backup into its folder in targets. If
// that fails, everything it added is removed again.
func (bm *BackupManager) restoreParts(backupDir string, parts []StoredPart, targets map[Part]string) error {
	var undo []func() error
	for _, part := range parts {
		dir, wanted := targets[part.Name]
		if !wanted {
			continue
		}
		folder, err := openFolder(dir)
		if err != nil {
			err = fmt.Errorf("failed to open %s: %w", dir, err)
		} else {
			defer folder.Close()
			undo = append(undo, folder.removeAdded)
			if part.Name == PartSettings {
				folder.only = map[string]bool{settingsFile: true}
			}
			err = bm.restoreFolder(backupDir, part, folder)
		}
		if err != nil {
			for _, remove := range slices.Backward(undo) {
				err = errors.Join(err, remove())
			}
			return err
		}
	}
	return nil
}

// RestoreFiles puts single files back as they are in backup id and removes
// others. Nothing else changes. If it fails, the files get back the content
// they have in backup previous, which must be of the state before this call.
func (bm *BackupManager) RestoreFiles(id, previous string, restore, remove []File) error {
	before, err := bm.BackupChecksums(previous)
	if err != nil {
		return err
	}
	if err = bm.restoreFiles(id, restore, remove); err == nil {
		return nil
	}
	existed := slices.DeleteFunc(slices.Concat(restore, remove), func(file File) bool { return before[file] == "" })
	if rollbackErr := bm.restoreFiles(previous, existed, nil); rollbackErr != nil {
		return fmt.Errorf("%w; putting the files from before back also failed (%w); they are kept in backup %s", err, rollbackErr, previous)
	}
	return fmt.Errorf("%w; every file from before was put back", err)
}

func (bm *BackupManager) restoreFiles(id string, restore, remove []File) (err error) {
	backupDir, metadata, err := bm.open(id)
	if err != nil {
		return err
	}
	targets := map[Part]*restoreTarget{}
	defer func() {
		for _, target := range targets {
			if err != nil {
				err = errors.Join(err, target.removeAdded())
			}
			_ = target.Close()
		}
	}()
	for _, file := range slices.Concat(restore, remove) {
		if err := validatePath(filepath.FromSlash(file.Path)); err != nil {
			return err
		}
		if targets[file.Part] != nil {
			continue
		}
		dir, err := bm.PartDir(file.Part)
		if err != nil {
			return err
		}
		if targets[file.Part], err = openFolder(dir); err != nil {
			delete(targets, file.Part)
			return fmt.Errorf("failed to open %s: %w", dir, err)
		}
		targets[file.Part].only = map[string]bool{}
	}
	for _, file := range restore {
		targets[file.Part].only[filepath.FromSlash(file.Path)] = true
	}

	for _, part := range metadata.Contents() {
		target := targets[part.Name]
		if target == nil || len(target.only) == 0 {
			continue
		}
		// Only new folders get the permissions from the backup.
		folders := map[string]os.FileMode{}
		for name := range target.only {
			for folder := filepath.Dir(name); folder != "."; folder = filepath.Dir(folder) {
				key := filepath.ToSlash(folder)
				if mode, known := part.Folders[key]; known && !pathExists(filepath.Join(target.Name(), folder)) {
					folders[key] = mode
				}
			}
		}
		part.Folders = folders
		if err := bm.restoreFolder(backupDir, part, target); err != nil {
			return err
		}
	}
	for _, file := range restore {
		if !targets[file.Part].written[filepath.FromSlash(file.Path)] {
			return fmt.Errorf("backup %s has no file %s", id, file.Path)
		}
	}
	for _, file := range remove {
		if err := targets[file.Part].Remove(filepath.FromSlash(file.Path)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to remove %s: %w", file.Path, err)
		}
	}
	for _, file := range remove {
		targets[file.Part].removeEmptyFolders(filepath.Dir(filepath.FromSlash(file.Path)))
	}
	return nil
}

// removeEmptyFolders removes the folder name and the ones above it for as long
// as they are empty.
func (t *restoreTarget) removeEmptyFolders(name string) {
	for ; name != "."; name = filepath.Dir(name) {
		info, err := t.Lstat(name)
		if err != nil || !info.IsDir() || t.Remove(name) != nil {
			return // not empty, or a link of the user
		}
	}
}

// walkFiles calls each for every file below dir by relative path, in lexical
// order. dir can be a link, for example into the user's dotfiles. A link to a
// folder below it is an error, because a restore never writes through one.
func walkFiles(dir string, each func(name string)) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	return filepath.WalkDir(resolved, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(resolved, path)
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			if target, err := os.Stat(path); err == nil && target.IsDir() {
				return fmt.Errorf("%s is a link to a folder, which a backup can't hold; replace it with a folder, or link the files in it", filepath.Join(dir, name))
			}
		}
		each(name)
		return nil
	})
}
