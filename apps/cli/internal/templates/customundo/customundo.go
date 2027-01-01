// Package customundo keeps what undoing a `devex template custom` command needs.
// Custom templates are not part of the configuration that backups hold, so each
// command keeps the template it changes in a folder of its own.
package customundo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// Create, Install, Update and Remove are the undo operations this package covers.
	Create  = "template-create"
	Install = "template-install"
	Update  = "template-update"
	Remove  = "template-remove"

	// MetadataKey is the undo operation metadata key that holds a Change.
	MetadataKey = "template_change"
	// RegistryFile lists the installed templates, in the custom templates folder.
	RegistryFile = "registry.yaml"
	// ManifestFile describes a template, in the template's folder.
	ManifestFile = "manifest.yaml"

	keptDir = ".undo"
	// maxKept is how many changes keep their copy. The undo history is as long.
	maxKept = 20
)

// Handles reports whether operation is one that only a Change can undo.
func Handles(operation string) bool {
	switch operation {
	case Create, Install, Update, Remove:
		return true
	}
	return false
}

// Change is what a command did to one template, and where the copy from before is.
type Change struct {
	// CustomDir is the custom templates folder. Dir and Kept are relative to it.
	CustomDir string `json:"custom_dir"`
	ID        string `json:"id"`
	// Dir is the template's folder.
	Dir string `json:"dir"`
	// Kept is the folder with the copies.
	Kept string `json:"kept"`
	// Folder says that the command replaces or removes the whole folder. If not,
	// it changes only the manifest.
	Folder bool `json:"folder"`
}

// The folder identifies the owner even when the saved ID has no organization.
func (c Change) reference() (string, error) {
	parts := strings.Split(filepath.ToSlash(c.Dir), "/")
	if filepath.IsLocal(c.Dir) && filepath.Clean(c.Dir) == filepath.FromSlash(c.Dir) {
		switch {
		case len(parts) == 2 && parts[0] == "user":
			return parts[1], nil
		case len(parts) == 3 && parts[0] == "team":
			return Reference(parts[1], parts[2]), nil
		}
	}
	return "", fmt.Errorf("invalid folder %q for template %s", c.Dir, c.ID)
}

func (c Change) entry() string  { return filepath.Join(c.Kept, "entry.yaml") }
func (c Change) before() string { return filepath.Join(c.Kept, "before") }
func (c Change) after() string  { return filepath.Join(c.Kept, "after") }

// started says that an undo began, and whether there was a folder to put back.
func (c Change) started() string { return filepath.Join(c.Kept, "started") }

// Begin keeps the template's registry entry and its manifest or, with folder,
// moves its whole folder away. If dir is a link, only the link moves.
func Begin(customDir, id, dir string, folder bool) (Change, error) {
	change := Change{CustomDir: customDir, ID: id, Dir: dir, Folder: folder}
	root, err := os.OpenRoot(customDir)
	if err != nil {
		return change, err
	}
	defer root.Close()
	if err := change.keep(root); err != nil {
		err = fmt.Errorf("failed to keep a copy of template %s for undo: %w", id, err)
		if change.Kept != "" {
			err = errors.Join(err, root.RemoveAll(change.Kept))
		}
		return change, err
	}
	return change, nil
}

// keep moves the folder as its last step, so nothing has moved when it fails.
func (c *Change) keep(root *os.Root) error {
	ref, err := c.reference()
	if err != nil {
		return err
	}
	registry, err := readRegistry(root)
	if err != nil {
		return err
	}
	if c.Kept, err = newKept(root); err != nil {
		return err
	}
	if entry, ok := registry.templates()[ref]; ok {
		data, err := yaml.Marshal(entry)
		if err != nil {
			return err
		}
		if err := root.WriteFile(c.entry(), data, 0600); err != nil {
			return err
		}
	}
	if c.Folder {
		_, err := move(root, c.Dir, c.before())
		return err
	}
	data, err := root.ReadFile(filepath.Join(c.Dir, ManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return root.WriteFile(c.before(), data, 0600)
}

// Cancel puts everything back after the command failed with cause, and returns
// that error.
func (c Change) Cancel(cause error) error {
	if _, err := c.Restore(); err != nil {
		return errors.Join(cause, fmt.Errorf("failed to put template %s back, its copy is in %s: %w", c.ID, filepath.Join(c.CustomDir, c.Kept), err))
	}
	root, err := os.OpenRoot(c.CustomDir)
	if err != nil {
		return cause
	}
	defer root.Close()
	_ = root.RemoveAll(c.Kept)
	return cause
}

// Check reports why Restore would refuse, and changes nothing.
func (c Change) Check() error {
	if _, err := c.reference(); err != nil {
		return err
	}
	root, err := os.OpenRoot(c.CustomDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Stat(c.Kept); err != nil {
		return fmt.Errorf("the copy of template %s is gone, so nothing was changed: %w", c.ID, err)
	}
	if _, err := readRegistry(root); err != nil {
		return err
	}
	if !c.Folder && exists(root, c.before()) {
		if _, err := root.Stat(c.Dir); err != nil {
			return fmt.Errorf("the folder of template %s is gone, so nothing was changed: %w", c.ID, err)
		}
	}
	return nil
}

// Restore puts the template back the way it was before the change. Whatever is
// in its place now is kept. Restore returns where, or "" if nothing was there.
func (c Change) Restore() (string, error) {
	ref, err := c.reference()
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(c.CustomDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if _, err := root.Stat(c.Kept); err != nil {
		return "", fmt.Errorf("the copy of template %s is gone, so nothing was changed: %w", c.ID, err)
	}
	registry, err := readRegistry(root)
	if err != nil {
		return "", err
	}
	delete(registry.templates(), ref)
	switch data, err := root.ReadFile(c.entry()); {
	case err == nil:
		var entry any
		if err := yaml.Unmarshal(data, &entry); err != nil {
			return "", err
		}
		// Older installs replaced another owner's entry with the same bare ID,
		// but left that owner's template in its folder.
		org, id := entryIdentity(entry)
		owner, templates := Reference(org, id), registry.templates()
		if _, listed := templates[owner]; owner == ref || !listed && id != "" && exists(root, folder(org, id)) {
			templates[owner] = entry
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", err
	}

	var replaced string
	if c.Folder {
		replaced, err = c.restoreFolder(root)
	} else {
		replaced, err = c.restoreManifest(root)
	}
	if err != nil {
		return replaced, err
	}
	registry["updated_at"] = time.Now()
	data, err := yaml.Marshal(registry)
	if err != nil {
		return replaced, err
	}
	// Renamed into place, so a full disk can't cut the list short.
	if err := root.WriteFile(RegistryFile+".tmp", data, 0600); err != nil {
		return replaced, err
	}
	return replaced, root.Rename(RegistryFile+".tmp", RegistryFile)
}

// restoreFolder can run again after an undo that stopped halfway: it does only
// what is left, so neither folder gets lost.
func (c Change) restoreFolder(root *os.Root) (string, error) {
	hadFolder := exists(root, c.before())
	switch saved, err := root.ReadFile(c.started()); {
	case errors.Is(err, fs.ErrNotExist):
		if err := root.WriteFile(c.started(), []byte(strconv.FormatBool(hadFolder)), 0600); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	default:
		hadFolder = string(saved) == "true"
	}
	if restored := hadFolder && !exists(root, c.before()); !restored {
		if !exists(root, c.after()) {
			if _, err := move(root, c.Dir, c.after()); err != nil {
				return "", err
			}
		}
		if _, err := move(root, c.before(), c.Dir); err != nil {
			return "", err
		}
	}
	if !exists(root, c.after()) {
		return "", nil
	}
	return filepath.Join(c.CustomDir, c.after()), nil
}

func exists(root *os.Root, name string) bool {
	_, err := root.Lstat(name)
	return err == nil
}

// restoreManifest moves the manifest that is there now away, because it can hold
// edits made after the change. Like restoreFolder, it can run again after an
// undo that stopped halfway.
func (c Change) restoreManifest(root *os.Root) (string, error) {
	data, err := root.ReadFile(c.before())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if _, err := root.Stat(c.Dir); err != nil {
		return "", fmt.Errorf("the folder of template %s is gone, so nothing was changed: %w", c.ID, err)
	}
	replaced, next := "", c.after()
	for n := 2; exists(root, next); n++ {
		replaced, next = filepath.Join(c.CustomDir, next), fmt.Sprintf("%s-%d", c.after(), n)
	}
	manifest := filepath.Join(c.Dir, ManifestFile)
	current, err := root.ReadFile(manifest)
	if err == nil && bytes.Equal(current, data) {
		return replaced, nil
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return replaced, err
	}
	if moved, err := move(root, manifest, next); err != nil {
		return replaced, err
	} else if moved {
		replaced = filepath.Join(c.CustomDir, next)
	}
	return replaced, createFile(root, manifest, data)
}

// createFile fails if name exists, so it can't overwrite a file that an editor
// has just saved there.
func createFile(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

// Decode reads a Change from the metadata of an undo operation.
func Decode(value any) (Change, error) {
	var change Change
	data, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(data, &change)
	}
	if err != nil {
		return change, fmt.Errorf("failed to read the saved template change: %w", err)
	}
	if filepath.Dir(change.Kept) != keptDir || !filepath.IsLocal(change.Kept) || !filepath.IsLocal(change.Dir) {
		return change, fmt.Errorf("the saved change of template %q has an invalid path", change.ID)
	}
	return change, nil
}

// move renames from to to and reports whether from was there.
func move(root *os.Root, from, to string) (bool, error) {
	if _, err := root.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := root.MkdirAll(filepath.Dir(to), 0750); err != nil {
		return false, err
	}
	if err := root.Rename(from, to); err != nil {
		return false, err
	}
	return true, nil
}

// Prune removes the oldest copies. It runs after a change is recorded, so a
// command that fails costs no earlier one its undo.
func Prune(customDir string) error {
	root, err := os.OpenRoot(customDir)
	if err != nil {
		return err
	}
	defer root.Close()
	// Sorted by name, and the names are times.
	entries, err := fs.ReadDir(root.FS(), keptDir)
	if err != nil {
		return err
	}
	for ; len(entries) > maxKept; entries = entries[1:] {
		if err := root.RemoveAll(filepath.Join(keptDir, entries[0].Name())); err != nil {
			return err
		}
	}
	return nil
}

// newKept creates an empty folder for one change.
func newKept(root *os.Root) (string, error) {
	if err := root.MkdirAll(keptDir, 0700); err != nil {
		return "", err
	}
	name := filepath.Join(keptDir, fmt.Sprintf("%020d", time.Now().UnixNano()))
	return name, root.Mkdir(name, 0700)
}

// Reference is the registry key for one personal or team template.
func Reference(org, id string) string {
	if org == "" {
		return id
	}
	return org + "/" + id
}

func folder(org, id string) string {
	if org == "" {
		return filepath.Join("user", id)
	}
	return filepath.Join("team", org, id)
}

// Index uses the manifests because older registries used bare IDs even for teams.
func Index[T any](entries map[string]T, identity func(T) (string, string)) (map[string]T, error) {
	result := make(map[string]T, len(entries))
	for key, entry := range entries {
		org, id := identity(entry)
		if id == "" {
			return nil, fmt.Errorf("template registry entry %q is not valid: missing ID", key)
		}
		ref := Reference(org, id)
		if _, exists := result[ref]; exists {
			return nil, fmt.Errorf("duplicate template %s at registry key %q", ref, key)
		}
		result[ref] = entry
	}
	return result, nil
}

// registryFile is the registry with every field it has, known here or not.
type registryFile map[string]any

func (r registryFile) templates() map[string]any {
	templates, ok := r["templates"].(map[string]any)
	if !ok {
		templates = map[string]any{}
		r["templates"] = templates
	}
	return templates
}

func readRegistry(root *os.Root) (registryFile, error) {
	registry := map[string]any{"version": "1.0.0"}
	data, err := root.ReadFile(RegistryFile)
	if errors.Is(err, fs.ErrNotExist) {
		return registry, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, &registry); err != nil {
		return nil, fmt.Errorf("failed to read the template list: %w", err)
	}
	entries, err := Index(registryFile(registry).templates(), entryIdentity)
	if err != nil {
		return nil, err
	}
	registry["templates"] = entries
	return registry, nil
}

func entryIdentity(value any) (string, string) {
	entry, _ := value.(map[string]any)
	org, _ := entry["organization"].(string)
	id, _ := entry["id"].(string)
	return org, id
}
