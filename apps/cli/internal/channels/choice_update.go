package channels

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

// Candidate is decoded from the exact bytes about to replace the active file.
type Candidate struct {
	Preferences Preferences
	Conflicts   []ConflictChoice
}

type ChoiceUpdate struct {
	Conflicts []ConflictChoice
	// Backends holds the applications whose backend was chosen.
	Backends       []types.CrossPlatformApp
	Validate       func(Candidate) error
	Backup         func(string)
	AddDefinitions func() error
}

func (u ChoiceUpdate) addConflicts(root *yaml.Node) error {
	if len(u.Conflicts) == 0 {
		return nil
	}
	list := configSection(root, ConflictKey)
	if list.Kind == 0 {
		list.Kind = yaml.SequenceNode
	}
	if list.Kind != yaml.SequenceNode {
		return errors.New("conflict_choices must be a list")
	}
	for _, c := range u.Conflicts {
		node := new(yaml.Node)
		if err := node.Encode(c); err != nil {
			return err
		}
		if !replaceChoice(list, c, node) {
			list.Content = append(list.Content, node)
		}
	}
	return nil
}

// A file's previous keeper may be absent from the current plan. Choosing
// another writer replaces that decision instead of creating a duplicate.
func replaceChoice(list *yaml.Node, choice ConflictChoice, value *yaml.Node) bool {
	for i, node := range list.Content {
		var previous ConflictChoice
		if node.Decode(&previous) == nil && choice.SameDecision(previous) {
			list.Content[i] = value
			return true
		}
	}
	return false
}

// CheckChoicesFile does the read and decode parts of SaveChoices without
// changing the file or creating a backup.
func CheckChoicesFile(home, path string) error {
	return editConfig(path, func(*yaml.Node) error { return nil }, func(_ string, data []byte) error {
		return (ChoiceUpdate{}).check(home, path, data)
	})
}

func checkAppSettings(v *viper.Viper, section string) error {
	raw := v.Get(section)
	if raw == nil {
		return nil
	}
	entries, ok := toStringKeyedMap(raw)
	if !ok {
		return fmt.Errorf("%s must be a YAML mapping", section)
	}
	for key, entry := range entries {
		value, ok := entry.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s.%s must be a non-empty string", section, key)
		}
	}
	return nil
}

func (u ChoiceUpdate) check(home, path string, data []byte) error {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return err
	}
	for _, section := range []string{"channels", BackendKey} {
		if err := checkAppSettings(v, section); err != nil {
			return err
		}
	}
	choices, err := ConflictChoices(v)
	if err != nil {
		return err
	}
	// SaveChoices checks provider roles for a new stack before editing.
	if _, err := ParseStack(v.Get("stack")); err != nil {
		return err
	}
	if u.Validate == nil {
		return nil
	}
	// The list is decoded by the ordinary loader, including case-sensitive
	// aliases. Refuse a concurrent edit instead of validating a stale list.
	if path == ActiveConfigPath(home) && !reflect.DeepEqual(v.Get("applications"), viper.Get("applications")) {
		return errors.New("applications changed since the plan was shown; review the plan again")
	}
	return u.Validate(Candidate{Preferences: preferences(v), Conflicts: choices})
}

func (u ChoiceUpdate) commit(home, path string) func(string, []byte) error {
	return func(target string, data []byte) error {
		if err := u.check(home, path, data); err != nil {
			return fmt.Errorf("validate %s: %w", path, err)
		}
		if !isUserConfig(home, path) {
			saved, err := privateBackup(path)
			if err != nil {
				return fmt.Errorf("back up %s: %w", path, err)
			}
			if saved != "" && u.Backup != nil {
				u.Backup(saved)
			}
			if u.AddDefinitions == nil {
				return replaceConfig(target, data)
			}
		}
		return u.commitWithUndo(home, path, target, data)
	}
}

// isUserConfig reports whether path is the user config.yaml, whose changes undo
// tracks. --config can name it in another way.
func isUserConfig(home, path string) bool {
	named, err := os.Stat(path)
	if user, userErr := os.Stat(UserConfigPath(home)); err == nil && userErr == nil {
		return os.SameFile(named, user)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	return configfiles.FileKey(absolute) == configfiles.FileKey(UserConfigPath(home))
}

func (u ChoiceUpdate) commitWithUndo(home, path, target string, data []byte) error {
	local := isUserConfig(home, path)
	if _, err := os.Stat(path); local && path != target && errors.Is(err, fs.ErrNotExist) {
		// Undo removes a file that wasn't there. For a link to a missing file
		// that would be the link, so start from an empty file instead.
		if err := replaceConfig(target, nil); err != nil {
			return err
		}
	}
	manager := undo.NewUndoManager(filepath.Dir(UserConfigPath(home)))
	operation := "choices"
	if u.AddDefinitions != nil {
		operation = "add-choices"
	}
	op, err := manager.RecordOperation(operation, "Save installation choices", path, nil)
	if err != nil {
		return err
	}
	if u.Backup != nil {
		u.Backup(op.BackupID + " (devex undo)")
	}
	replace := func() error { return replaceConfig(target, data) }
	record := func() error { return manager.UpdateOperation(op.ID) }
	steps := []func() error{replace, record}
	if !local {
		// Undo doesn't know this file, so replace it when nothing else can fail.
		steps = []func() error{record, replace}
	}
	if u.AddDefinitions != nil {
		steps = slices.Insert(steps, 0, u.AddDefinitions)
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return errors.Join(err, manager.RollbackFiles(*op))
		}
	}
	return nil
}

func privateBackup(path string) (string, error) {
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	existing, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".bak-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, bytes.NewReader(data))
	if err = errors.Join(err, keepOwner(f, existing), f.Sync(), f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
