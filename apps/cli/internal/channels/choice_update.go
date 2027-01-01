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

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

// Candidate is decoded from the exact bytes about to replace the active file.
type Candidate struct {
	Preferences Preferences
	Conflicts   []ConflictChoice
}

type ChoiceUpdate struct {
	Conflicts      []ConflictChoice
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

func (u ChoiceUpdate) check(path string, data []byte) error {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return err
	}
	choices, err := ConflictChoices(v)
	if err != nil {
		return err
	}
	stack, err := ParseStack(v.Get("stack"))
	if err != nil {
		return err
	}
	if err := stack.Validate(); err != nil {
		return err
	}
	if u.Validate == nil {
		return nil
	}
	// The list is decoded by the ordinary loader, including case-sensitive
	// aliases. Refuse a concurrent edit instead of validating a stale list.
	if path == viper.ConfigFileUsed() && !reflect.DeepEqual(v.Get("applications"), viper.Get("applications")) {
		return errors.New("applications changed since the plan was shown; review the plan again")
	}
	return u.Validate(Candidate{Preferences: preferences(v), Conflicts: choices})
}

func (u ChoiceUpdate) commit(home, path string) func(string, []byte) error {
	return func(target string, data []byte) error {
		if err := u.check(path, data); err != nil {
			return fmt.Errorf("validate %s: %w", path, err)
		}
		local := filepath.Clean(path) == filepath.Clean(UserConfigPath(home))
		if !local {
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

func (u ChoiceUpdate) commitWithUndo(home, path, target string, data []byte) error {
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
	if u.AddDefinitions != nil {
		err = u.AddDefinitions()
	}
	if err == nil {
		err = replaceConfig(target, data)
	}
	if err == nil {
		err = manager.UpdateOperation(op.ID)
	}
	if err != nil {
		return errors.Join(err, manager.RollbackFiles(*op))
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
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".bak-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, bytes.NewReader(data))
	if err = errors.Join(err, homeowner.Own(f), f.Sync(), f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
