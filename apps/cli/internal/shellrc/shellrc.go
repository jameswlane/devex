// Package shellrc applies declarative shell actions to the selected shell only.
package shellrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/hookscope"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const actionsHelperArg = "__devex-shell-actions"

// shells are the shells whose startup files DevEx writes.
var shells = []string{"bash", "zsh", "fish"}

type shellKey struct{}

type actionsRequest struct {
	// Hook holds only shell actions.
	Hook   types.InstallCommand `json:"hook,omitzero"`
	Shell  string               `json:"shell,omitempty"`
	Remove *removeRequest       `json:"remove,omitempty"`
	// Preview asks for the changes without making them.
	Preview bool `json:"preview,omitempty"`
}

// Action is one line ApplyActions puts in a startup file.
type Action struct {
	// Entry is the line; Dir is the PATH directory it adds and Alias the alias it
	// defines. Both are empty for shell_init.
	Entry string `json:"entry"`
	Dir   string `json:"dir,omitempty"`
	Alias string `json:"alias,omitempty"`
	// Present means the shell already has it, so nothing is written.
	Present bool `json:"present,omitempty"`
}

// Preview lists what ApplyActions would put in File.
type Preview struct {
	File    string   `json:"file"`
	Actions []Action `json:"actions,omitempty"`
}

type removeRequest struct {
	Remove Actions `json:"remove"`
	Keep   Actions `json:"keep"`
	DryRun bool    `json:"dry_run,omitempty"`
}

// Actions are the shell_init and alias lines, by shell, and PATH directories
// that one or more applications declare.
type Actions struct {
	Init map[string][]string `json:"init,omitempty"`
	Dirs []string            `json:"dirs,omitempty"`
}

// Add collects the actions of b that a doesn't have into a.
func (a *Actions) Add(b Actions) {
	for shell, lines := range b.Init {
		if a.Init == nil {
			a.Init = map[string][]string{}
		}
		a.Init[shell] = appendNew(a.Init[shell], lines)
	}
	a.Dirs = appendNew(a.Dirs, b.Dirs)
}

func appendNew(have, more []string) []string {
	for _, value := range more {
		if !slices.Contains(have, value) {
			have = append(have, value)
		}
	}
	return have
}

// Empty reports whether a holds no lines and no directories.
func (a Actions) Empty() bool { return len(a.Init) == 0 && len(a.Dirs) == 0 }

// Removed lists the entries taken out of one startup file.
type Removed struct {
	Path    string   `json:"path"`
	Entries []string `json:"entries"`
}

// WithShell carries setup's explicit shell choice through installer calls.
func WithShell(ctx context.Context, shell string) context.Context {
	return context.WithValue(ctx, shellKey{}, shell)
}

// SelectedShell returns the explicit choice, falling back to the current shell.
func SelectedShell(ctx context.Context) string {
	if shell, ok := ctx.Value(shellKey{}).(string); ok {
		return shell
	}
	// Git Bash on Windows sets SHELL to a path ending in bash.exe.
	return strings.TrimSuffix(filepath.Base(os.Getenv("SHELL")), ".exe")
}

// ApplyActions is ApplyHook for shell_init lines and PATH directories.
func ApplyActions(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	return ApplyHook(ctx, types.InstallCommand{ShellInit: init, Path: dirs})
}

// ApplyHook merges a hook's shell actions with other managed shell entries.
func ApplyHook(ctx context.Context, hook types.InstallCommand) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	defer hookscope.Write()()
	user, err := homeowner.InvokingUser()
	if err != nil {
		return false, err
	}
	if user != nil {
		return applyActionsAsUser(ctx, hook)
	}
	return applyActionsInProcess(ctx, hook)
}

// PreviewActions is PreviewHook for shell_init lines and PATH directories.
func PreviewActions(ctx context.Context, init map[string]string, dirs []string) (Preview, error) {
	return PreviewHook(ctx, types.InstallCommand{ShellInit: init, Path: dirs})
}

// PreviewHook reports what ApplyHook would do for the same user, shell and
// startup file, without changing anything.
func PreviewHook(ctx context.Context, hook types.InstallCommand) (Preview, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return Preview{}, err
	}
	if user == nil {
		return previewActionsInProcess(ctx, hook)
	}
	stdout, err := runActionsAsUser(ctx, actionsRequest{Hook: shellActionsOf(hook), Preview: true})
	if err != nil {
		return Preview{}, fmt.Errorf("preview shell actions as user: %w", err)
	}
	var preview Preview
	if err := json.Unmarshal(stdout, &preview); err != nil {
		return Preview{}, fmt.Errorf("parse shell actions preview: %w", err)
	}
	return preview, nil
}

// shellActionsOf returns hook without its commands.
func shellActionsOf(hook types.InstallCommand) types.InstallCommand {
	return types.InstallCommand{ShellInit: hook.ShellInit, Path: hook.Path, Alias: hook.Alias}
}

func runActionsAsUser(ctx context.Context, req actionsRequest) ([]byte, error) {
	// Forward only an explicit WithShell selection; otherwise let sudo -H -u
	// supply the invoking user's login $SHELL in the child process.
	if shell, ok := ctx.Value(shellKey{}).(string); ok {
		req.Shell = shell
	}
	return homeowner.RunSelf(ctx, actionsHelperArg, req)
}

func applyActionsAsUser(ctx context.Context, hook types.InstallCommand) (bool, error) {
	stdout, err := runActionsAsUser(ctx, actionsRequest{Hook: shellActionsOf(hook)})
	if err != nil {
		return false, fmt.Errorf("apply shell actions as user: %w", err)
	}
	changed, err := strconv.ParseBool(strings.TrimSpace(string(stdout)))
	if err != nil {
		return false, fmt.Errorf("parse shell actions helper result %q: %w", strings.TrimSpace(string(stdout)), err)
	}
	return changed, nil
}

// RemoveActions takes the entries for remove out of the DevEx block of every
// supported shell's startup file, because the shell chosen at install time isn't
// recorded. It leaves entries that keep also has, and all lines outside the
// block. A dry run only reports.
func RemoveActions(ctx context.Context, remove, keep Actions, dryRun bool) ([]Removed, error) {
	if err := ctx.Err(); err != nil || remove.Empty() {
		return nil, err
	}
	defer hookscope.Write()()
	req := removeRequest{Remove: remove, Keep: keep, DryRun: dryRun}
	user, err := homeowner.InvokingUser()
	if err != nil {
		return nil, err
	}
	if user == nil {
		return removeActionsInProcess(req)
	}
	stdout, err := homeowner.RunSelf(ctx, actionsHelperArg, actionsRequest{Remove: &req})
	if err != nil {
		return nil, fmt.Errorf("remove shell actions as user: %w", err)
	}
	var removed []Removed
	if err := json.Unmarshal(stdout, &removed); err != nil {
		return nil, fmt.Errorf("parse shell actions helper result %q: %w", strings.TrimSpace(string(stdout)), err)
	}
	return removed, nil
}

func removeActionsInProcess(req removeRequest) ([]Removed, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	removed := []Removed{}
	var failures []error
	for _, shell := range shells {
		path := startupFile(home, shell)
		entries, err := managed.RemoveEntries(path, actionEntries(req.Remove, shell, home), actionEntries(req.Keep, shell, home), req.DryRun)
		if err != nil {
			failures = append(failures, err)
		}
		if len(entries) > 0 {
			removed = append(removed, Removed{Path: path, Entries: entries})
		}
	}
	return removed, errors.Join(failures...)
}

// actionEntries lists the block entries that a's actions may have written for
// shell. A directory in the home counts in both its absolute and its ~/ form,
// since two applications can spell it differently.
func actionEntries(a Actions, shell, home string) []string {
	entries := append([]string(nil), a.Init[shell]...)
	for _, dir := range a.Dirs {
		forms := []string{dir}
		expanded := expandHome(dir, home)
		if rel, err := filepath.Rel(home, expanded); err == nil && filepath.IsLocal(rel) {
			forms = append(forms, expanded, "~/"+filepath.ToSlash(rel))
		}
		for _, form := range forms {
			if entry, err := managed.PathEntry(shell, form); err == nil {
				entries = append(entries, entry)
			}
		}
	}
	return entries
}

// EntryKey is equal for lines that the DevEx block treats as the same entry.
func EntryKey(entry string) string { return managed.Key(entry) }

// aliasEntry returns the startup line that defines an alias in shell. The value
// is quoted, so the shell reads it as text and runs it only when the alias is
// used.
func aliasEntry(shell, name, value string) string {
	if shell == "fish" {
		// fish's own alias builds a function and runs its text, so a value such
		// as "a; end; b" would run b at startup. abbr keeps the value as text.
		// Without -g, fish before 3.6 saves it for good, outside this file.
		return fmt.Sprintf("abbr -a -g -- %s '%s'", name, strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value))
	}
	return fmt.Sprintf("alias %s='%s'", name, strings.ReplaceAll(value, `'`, `'\''`))
}

func expandHome(dir, home string) string {
	dir = strings.ReplaceAll(strings.ReplaceAll(dir, "${HOME}", home), "$HOME", home)
	if strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~/"))
	}
	return dir
}

// startupFile returns the file that shell's actions go into, or "" for an
// unsupported shell.
func startupFile(home, shell string) string {
	switch shell {
	case "bash":
		return filepath.Join(home, ".bashrc")
	case "zsh":
		return filepath.Join(home, ".zshrc")
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish")
	}
	return ""
}

// RunActionsHelper handles the private subprocess entry point for applying and
// removing shell actions as the invoking user before normal CLI initialization.
func RunActionsHelper(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != actionsHelperArg {
		return false, nil
	}
	if len(args) != 1 {
		err := fmt.Errorf("unexpected arguments for %s", actionsHelperArg)
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	var req actionsRequest
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	if req.Remove != nil {
		removed, err := removeActionsInProcess(*req.Remove)
		if err == nil {
			err = json.NewEncoder(stdout).Encode(removed)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
		}
		return true, err
	}
	if req.Shell != "" {
		ctx = WithShell(ctx, req.Shell)
	}
	var result any
	var err error
	if req.Preview {
		result, err = previewActionsInProcess(ctx, req.Hook)
	} else {
		result, err = applyActionsInProcess(ctx, req.Hook)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	return true, nil
}

func applyActionsInProcess(ctx context.Context, hook types.InstallCommand) (bool, error) {
	plan, err := planActions(ctx, hook)
	if err != nil {
		return false, err
	}
	entries := plan.missing()
	if len(entries) == 0 {
		return false, nil
	}
	return managed.Merge(plan.File, entries)
}

// previewActionsInProcess merges the planned lines into a private copy of the
// startup file, so the preview keeps and refuses the same lines as the real run.
func previewActionsInProcess(ctx context.Context, hook types.InstallCommand) (Preview, error) {
	plan, err := planActions(ctx, hook)
	if err != nil {
		return Preview{}, err
	}
	entries := plan.missing()
	if len(entries) == 0 {
		return plan, nil
	}
	_, before, err := managed.Read(plan.File)
	if err != nil {
		return Preview{}, err
	}
	content, err := os.ReadFile(plan.File)
	if err != nil && !os.IsNotExist(err) {
		return Preview{}, err
	}
	dir, err := os.MkdirTemp("", "devex-shell-preview-")
	if err != nil {
		return Preview{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	scratch := filepath.Join(dir, filepath.Base(plan.File))
	if err := os.WriteFile(scratch, content, 0o600); err != nil { //nolint:gosec // G703: scratch is in the directory created above
		return Preview{}, err
	}
	if _, err := managed.Merge(scratch, entries); err != nil {
		return Preview{}, err
	}
	_, after, err := managed.Read(scratch)
	if err != nil {
		return Preview{}, err
	}
	for i, action := range plan.Actions {
		entry := strings.TrimSpace(action.Entry)
		plan.Actions[i].Present = action.Present || slices.Contains(before, entry) || !slices.Contains(after, entry)
	}
	return plan, nil
}

func (p Preview) missing() []string {
	var entries []string
	for _, action := range p.Actions {
		if !action.Present {
			entries = append(entries, action.Entry)
		}
	}
	return entries
}

// planActions resolves the startup file of the selected shell and the lines
// for it. PATH directories the shell already has are marked present.
func planActions(ctx context.Context, hook types.InstallCommand) (Preview, error) {
	if err := (types.InstallCommand{Alias: hook.Alias}).Validate(); err != nil {
		return Preview{}, err
	}
	shell := SelectedShell(ctx)
	home, err := os.UserHomeDir()
	if err != nil {
		return Preview{}, err
	}
	plan := Preview{File: startupFile(home, shell)}
	if plan.File == "" {
		return Preview{}, fmt.Errorf("cannot apply shell actions: unsupported or unset shell %q", shell)
	}
	if line := hook.ShellInit[shell]; line != "" {
		plan.Actions = append(plan.Actions, Action{Entry: line})
	}
	for _, name := range slices.Sorted(maps.Keys(hook.Alias)) {
		plan.Actions = append(plan.Actions, Action{Entry: aliasEntry(shell, name, hook.Alias[name]), Alias: name})
	}
	content, err := os.ReadFile(plan.File)
	if err != nil && !os.IsNotExist(err) {
		return Preview{}, err
	}
	for _, dir := range hook.Path {
		expanded := expandHome(dir, home)
		if managed.HasPath(string(content), dir) {
			entry, _ := managed.PathEntry(shell, dir)
			plan.Actions = append(plan.Actions, Action{Entry: entry, Dir: dir, Present: true})
			continue
		}
		entry, err := managed.PathEntry(shell, dir)
		if err != nil {
			return Preview{}, err
		}
		// Retain an existing guard after this shell has put its directory on PATH.
		present := !strings.Contains(string(content), entry) && slices.Contains(filepath.SplitList(os.Getenv("PATH")), expanded)
		plan.Actions = append(plan.Actions, Action{Entry: entry, Dir: dir, Present: present})
	}
	return plan, nil
}
