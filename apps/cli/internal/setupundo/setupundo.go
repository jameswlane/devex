// Package setupundo records the system changes devex setup makes outside
// DevEx's own configuration (shell rc blocks, created files, Git identity, desktop settings)
// so `devex undo` can put each one back exactly as it was before setup ran.
//
// Changes are stored as typed records, never as command lines. Undo builds
// each restore command itself from validated fields, so a damaged or edited
// history file cannot make undo run anything other than resetting a known
// Git key, desktop setting or rc block. Rc block entries are shell code and
// cannot be authenticated; anyone able to edit the history file can already
// edit those rc files directly.
package setupundo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

// MetadataKey is the undo operation metadata key holding encoded changes.
const MetadataKey = "system_changes"

// Operation is the undo history operation name for setup runs.
const Operation = "setup"

// Change kinds.
const (
	KindVCSHost     = "vcs-host"
	KindShellRC     = "shell-rc"
	KindCreatedFile = "created-file"
	KindOhMyZsh     = "oh-my-zsh"
	KindGitConfig   = "git-config"
	KindGSettings   = "gsettings"
	KindKConfig     = "kconfig"
)

// kreadUnset marks a KDE key that had no value before setup wrote it.
const kreadUnset = "__devex_unset__"

var (
	gitIdentityKeys = []string{"user.name", "user.email"}
	gitAliasKey     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)
	gsettingsName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*(\.[A-Za-z0-9-]+)+$`)
	gsettingsKey    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	kconfigFile     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	kconfigSegment  = regexp.MustCompile(`^[^-\x00\n][^\x00\n]*$`)
)

// Change is one undoable system change and the state to restore.
type Change struct {
	HostChange  *vcshost.Undo `json:"host_change,omitempty"`
	Kind        string        `json:"kind"`
	Description string        `json:"description"`
	// Shell rc: the managed block before setup ran.
	Path    string   `json:"path,omitempty"`
	Existed bool     `json:"existed,omitempty"`
	Entries []string `json:"entries,omitempty"`
	// Target is where Path resolved after setup, so undo can refuse a symlink
	// that was repointed since.
	Target string `json:"target,omitempty"`
	// Checksum identifies a newly created file that undo may remove unchanged.
	Checksum string `json:"checksum,omitempty"`
	// Root is the setup-time defaults directory for a newly created file.
	Root string `json:"root,omitempty"`
	// Settings: the previous value, or Unset when the setting had none.
	Key    string `json:"key,omitempty"`
	Schema string `json:"schema,omitempty"`
	File   string `json:"file,omitempty"`
	Group  string `json:"group,omitempty"`
	Value  string `json:"value,omitempty"`
	Unset  bool   `json:"unset,omitempty"`
	// Installed guards removal of aliases and settings created by setup.
	Installed string `json:"installed,omitempty"`
}

// ShellRCPaths returns the rc files setup and its plugins may manage.
func ShellRCPaths(ctx context.Context, home string, profiles bool) ([]string, error) {
	paths := []string{
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".config", "fish", "config.fish"),
	}
	if profiles {
		editions, err := powershell.Editions(ctx)
		if err != nil {
			return paths, err
		}
		for _, e := range editions {
			paths = append(paths, e.Profile)
		}
	}
	return paths, nil
}

type rcState struct {
	exists  bool
	entries []string
}

// RCSnapshot is the managed-block state of shell rc files at one moment.
type RCSnapshot map[string]rcState

// SnapshotShellRC reads the managed block of each path. Unreadable or
// malformed files are left out, so they are never reported as changed.
func SnapshotShellRC(paths []string) RCSnapshot {
	snapshot := RCSnapshot{}
	for _, path := range paths {
		exists, entries, err := managed.Read(path)
		if err != nil {
			continue
		}
		snapshot[path] = rcState{exists: exists, entries: entries}
	}
	return snapshot
}

// Changes compares the current rc files with the snapshot and returns one
// change, holding the earlier state, for each managed block that changed.
func (s RCSnapshot) Changes() []Change {
	var changes []Change
	paths := make([]string, 0, len(s))
	for path := range s {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		before := s[path]
		exists, entries, err := managed.Read(path)
		if err != nil || (exists == before.exists && slices.Equal(entries, before.entries)) {
			continue
		}
		description := "DevEx block in " + path
		if !before.exists {
			description = "Created " + path
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			target = ""
		}
		changes = append(changes, Change{Kind: KindShellRC, Description: description, Path: path, Existed: before.exists, Entries: before.entries, Target: target})
	}
	return changes
}

// Runner runs one command and returns its standard output. Tests replace it.
type Runner func(ctx context.Context, argv []string) (string, error)

// ExecRunner runs argv without a shell, as the invoking user when elevated.
func ExecRunner(ctx context.Context, argv []string) (string, error) {
	var stdout, stderr bytes.Buffer
	err := homeowner.Run(ctx, homeowner.Command{Name: argv[0], Args: argv[1:]}, sdk.OperationIO{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return stdout.String(), fmt.Errorf("%s: %w", msg, err)
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}

// DesktopChanges reads every setting a desktop plan writes before the plan is
// applied. Commands it cannot read or restore are returned as errors so callers
// can report them; the others still undo.
func DesktopChanges(ctx context.Context, run Runner, plan [][]string) ([]Change, error) {
	var changes []Change
	var errs []error
	for _, command := range plan {
		switch {
		case len(command) == 5 && command[0] == "gsettings" && command[1] == "set":
			change := Change{Kind: KindGSettings, Description: "GNOME " + command[2] + " " + command[3], Schema: command[2], Key: command[3]}
			if err := validate(change); err != nil {
				errs = append(errs, err)
				continue
			}
			value, err := run(ctx, []string{"gsettings", "get", change.Schema, change.Key})
			if err != nil {
				errs = append(errs, fmt.Errorf("read %s %s: %w", change.Schema, change.Key, err))
				continue
			}
			change.Value = strings.TrimSpace(value)
			changes = append(changes, change)
		case len(command) == 8 && command[0] == "kwriteconfig5" && command[1] == "--file" && command[3] == "--group" && command[5] == "--key":
			change := Change{Kind: KindKConfig, Description: "KDE " + command[2] + " [" + command[4] + "] " + command[6], File: command[2], Group: command[4], Key: command[6]}
			if err := validate(change); err != nil {
				errs = append(errs, err)
				continue
			}
			value, err := run(ctx, []string{"kreadconfig5", "--file", change.File, "--group", change.Group, "--key", change.Key, "--default", kreadUnset})
			if err != nil {
				errs = append(errs, fmt.Errorf("read %s [%s] %s: %w", change.File, change.Group, change.Key, err))
				continue
			}
			change.Value = strings.TrimRight(value, "\n")
			if change.Value == kreadUnset {
				change.Value, change.Unset = "", true
			}
			changes = append(changes, change)
		default:
			data, _ := json.Marshal(command)
			errs = append(errs, fmt.Errorf("no undo for desktop command %s", data))
		}
	}
	return changes, errors.Join(errs...)
}

// validate rejects fields that could turn a restore into a different command.
func validate(change Change) error {
	switch change.Kind {
	case KindGitConfig:
		// Setup only creates missing aliases and configured settings. History
		// must never supply a replacement value for anything except identity.
		identity := slices.Contains(gitIdentityKeys, change.Key) && change.Installed == ""
		alias, isAlias := strings.CutPrefix(change.Key, "alias.")
		// Alias commands may hold control characters that settings reject.
		removable := gitsettings.CheckKey(change.Key) == nil && gitsettings.CheckValue(change.Key, change.Installed) == nil
		if isAlias {
			removable = gitAliasKey.MatchString(alias) && change.Installed != "" && !strings.ContainsAny(change.Installed, "\x00\r\n")
		}
		removeSetting := change.Unset && change.Value == "" && removable
		if !identity && !removeSetting {
			return fmt.Errorf("git key %q is not undoable", change.Key)
		}
	case KindGSettings:
		if !gsettingsName.MatchString(change.Schema) || !gsettingsKey.MatchString(change.Key) {
			return fmt.Errorf("invalid GNOME setting %q %q", change.Schema, change.Key)
		}
	case KindKConfig:
		if !kconfigFile.MatchString(change.File) || !kconfigSegment.MatchString(change.Group) || !kconfigSegment.MatchString(change.Key) {
			return fmt.Errorf("invalid KDE setting %q [%q] %q", change.File, change.Group, change.Key)
		}
	default:
		return fmt.Errorf("unknown change kind %q", change.Kind)
	}
	if strings.ContainsRune(change.Value, 0) {
		return fmt.Errorf("invalid value for %s", change.Description)
	}
	return nil
}

// restoreCommand builds the fixed command that restores a setting change.
func restoreCommand(change Change) ([]string, error) {
	if err := validate(change); err != nil {
		return nil, err
	}
	switch change.Kind {
	case KindGSettings:
		return []string{"gsettings", "set", change.Schema, change.Key, change.Value}, nil
	case KindKConfig:
		argv := []string{"kwriteconfig5", "--file", change.File, "--group", change.Group, "--key", change.Key}
		if change.Unset {
			return append(argv, "--delete"), nil
		}
		return append(argv, "--", change.Value), nil
	default:
		return nil, fmt.Errorf("not a desktop setting: %s", change.Kind)
	}
}

// Encode stores changes as a JSON string, which survives the undo history's
// YAML/JSON round trip unchanged.
func Encode(changes []Change) (string, error) {
	data, err := json.Marshal(changes)
	return string(data), err
}

// Decode reads changes stored by Encode.
func Decode(value any) ([]Change, error) {
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("setup undo metadata is %T, not a string", value)
	}
	var changes []Change
	if err := json.Unmarshal([]byte(text), &changes); err != nil {
		return nil, fmt.Errorf("decode setup undo metadata: %w", err)
	}
	return changes, nil
}

// GitRestorer delegates a validated Git configuration record to tool-git.
type GitRestorer func(ctx context.Context, key, value, installed string, unset bool) (string, error)

// RestoreWithMessages undoes changes newest first and returns messages
// for the user. Shell rc changes may only target known startup files. Every
// restore is idempotent, so a partly failed undo can be retried; restore keeps
// going after a failure and returns every failure.
func RestoreWithMessages(ctx context.Context, run Runner, home string, changes []Change, restoreGit GitRestorer) ([]string, error) {
	profiles := slices.ContainsFunc(changes, func(c Change) bool { return c.Kind == KindShellRC && strings.EqualFold(filepath.Ext(c.Path), ".ps1") })
	allowed, queryErr := ShellRCPaths(ctx, home, profiles)
	var messages []string
	errs := []error{queryErr}
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		var err error
		var message string
		switch change.Kind {
		case KindVCSHost:
			err = restoreHost(ctx, change.HostChange)
		case KindGitConfig:
			if err = validate(change); err == nil {
				if restoreGit == nil {
					err = errors.New("tool-git restorer unavailable")
				} else {
					message, err = restoreGit(ctx, change.Key, change.Value, change.Installed, change.Unset)
				}
			}
		case KindShellRC:
			// Exact match: a path spelled with ".." or through another
			// directory never reaches the filesystem.
			if !slices.Contains(allowed, change.Path) {
				err = fmt.Errorf("refusing to change %q: not a shell rc file in %s", change.Path, home)
			} else {
				err = restoreShellRC(change)
			}
		case KindCreatedFile:
			err = restoreCreatedFile(home, change)
		case KindOhMyZsh:
			message, err = restoreOhMyZsh(home, change)
		default:
			err = restoreSetting(ctx, run, change)
		}
		if message != "" {
			messages = append(messages, message)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", change.Description, err))
		}
	}
	return messages, errors.Join(errs...)
}

func restoreSetting(ctx context.Context, run Runner, change Change) error {
	argv, err := restoreCommand(change)
	if err != nil {
		return err
	}
	_, err = run(ctx, argv)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return nil
}

// restoreShellRC puts the managed block back as it was. Content outside the
// block, including user edits made since setup, is left alone. A file setup
// created is deleted only while it still holds nothing but a well-formed block.
func restoreShellRC(change Change) error {
	if change.Target != "" {
		current, err := filepath.EvalSymlinks(change.Path)
		if err == nil && current != change.Target {
			return fmt.Errorf("%s now points to %s, not %s as after setup; not changed", change.Path, current, change.Target)
		}
	}
	if !change.Existed {
		info, err := os.Lstat(change.Path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			only, err := managed.OnlyBlock(change.Path)
			if err != nil {
				return fmt.Errorf("not changed, fix the DevEx block markers first: %w", err)
			}
			if only {
				return removeCreatedRC(change.Path, info)
			}
		}
	}
	_, err := managed.Apply(change.Path, change.Entries)
	return err
}

// removeCreatedRC deletes a file setup created without ever losing content an
// editor wrote meanwhile: it moves the file into a fresh private directory
// beside it, checks the moved object is the one that was inspected and still
// holds only the block, and only then deletes it. Otherwise it puts the file
// back with a hard link, which never replaces a file saved at the path in the
// meantime, or keeps it in that directory and reports where.
func removeCreatedRC(path string, inspected os.FileInfo) error {
	dir, err := os.MkdirTemp(filepath.Dir(path), "."+filepath.Base(path)+".devex-undo-")
	if err != nil {
		return err
	}
	// Cache the file identity before renaming: on Windows os.SameFile loads
	// the file ID lazily by path, which fails once the source has been moved.
	_ = os.SameFile(inspected, inspected)
	aside := filepath.Join(dir, filepath.Base(path))
	if err := os.Rename(path, aside); err != nil {
		_ = os.Remove(dir)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	moved, err := os.Lstat(aside)
	unchanged := err == nil && os.SameFile(inspected, moved) && moved.Size() == inspected.Size() && moved.ModTime().Equal(inspected.ModTime())
	if unchanged {
		if only, onlyErr := managed.OnlyBlock(aside); onlyErr == nil && only {
			return errors.Join(os.Remove(aside), os.Remove(dir))
		}
	}
	if err := os.Link(aside, path); err == nil {
		_ = os.Remove(aside)
		_ = os.Remove(dir)
		return fmt.Errorf("%s changed while undo was checking it; not removed, run undo again", path)
	}
	return fmt.Errorf("%s changed while undo was removing it; its earlier content is kept at %s", path, aside)
}
