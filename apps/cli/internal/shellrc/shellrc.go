// Package shellrc applies declarative shell actions to the selected shell only.
package shellrc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/hookscope"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const actionsHelperArg = "__devex-shell-actions"

// PowerShell targets all installed Windows PowerShell hosts.
const PowerShell = "powershell"

var windows = runtime.GOOS == "windows"

// PinWindowsForTesting exercises the Windows shell selection rules on other hosts.
func PinWindowsForTesting(enabled bool) func() {
	old := windows
	windows = enabled
	return func() { windows = old }
}

var unixShells = []string{"bash", "zsh", "fish"}

func shells() []string {
	if windows {
		return append(unixShells, PowerShell)
	}
	return unixShells
}

type shellKey struct{}

type actionsRequest struct {
	// Hook holds only shell actions.
	Hook   types.InstallCommand `json:"hook,omitzero"`
	Shell  string               `json:"shell,omitempty"`
	Remove *removeRequest       `json:"remove,omitempty"`
	// Preview asks for the changes without making them.
	Preview bool `json:"preview,omitempty"`
}

// Action is one line ApplyHook puts in a startup file.
type Action struct {
	File string `json:"file"`
	// Entry is the line; Dir is the PATH directory it adds and Alias the alias it
	// defines. Both are empty for shell_init.
	Entry string `json:"entry"`
	Dir   string `json:"dir,omitempty"`
	Alias string `json:"alias,omitempty"`
	// Present means the shell already has it, so nothing is written.
	Present bool `json:"present,omitempty"`
	// fromProfile is set when a PowerShell profile already adds Dir.
	fromProfile bool
}

// Preview lists what ApplyHook would write and any editions it cannot configure.
type Preview struct {
	Shell    string   `json:"shell"`
	Failures []string `json:"failures,omitempty"`
	Actions  []Action `json:"actions,omitempty"`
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
	// A shared alias can be declared before PowerShell was ever used.
	profileAliases []string
}

// Add collects the actions of b that a doesn't have into a.
func (a *Actions) Add(b Actions) {
	for shell, lines := range b.Init {
		if a.Init == nil {
			a.Init = map[string][]string{}
		}
		a.Init[shell] = appendNew(a.Init[shell], lines)
	}
	a.profileAliases = appendNew(a.profileAliases, b.profileAliases)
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
	Shell   string   `json:"shell"`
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
	value := os.Getenv("SHELL")
	if value == "" && windows {
		return PowerShell
	}
	base := filepath.Base(strings.ReplaceAll(value, "\\", "/"))
	switch strings.TrimSuffix(strings.ToLower(base), ".exe") {
	case "pwsh", PowerShell:
		return PowerShell
	}
	return strings.TrimSuffix(base, ".exe")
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
		return removeActionsInProcess(ctx, req)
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

func removeActionsInProcess(ctx context.Context, req removeRequest) ([]Removed, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	removed := []Removed{}
	var failures []error
	profiles, err := removalProfiles(ctx, home, req.Remove)
	if err != nil {
		return nil, err
	}
	files := make([]Removed, 0, len(unixShells)+len(profiles))
	for _, shell := range unixShells {
		files = append(files, Removed{Shell: shell, Path: startupFile(home, shell)})
	}
	for _, path := range profiles {
		files = append(files, Removed{Shell: PowerShell, Path: path})
	}
	for _, file := range files {
		shell, path := file.Shell, file.Path
		entries, err := managed.RemoveEntries(path, actionEntries(req.Remove, shell, home), actionEntries(req.Keep, shell, home), req.DryRun)
		if err != nil {
			failures = append(failures, err)
		}
		if len(entries) > 0 {
			removed = append(removed, Removed{Shell: shell, Path: path, Entries: entries})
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
func EntryKey(file, entry string) string { return managed.ForPath(file).Key(entry) }

func shellKeyForEntry(shell, entry string) string {
	switch shell {
	case PowerShell:
		return EntryKey(ProfileName, entry)
	case "fish":
		return EntryKey(startupFile("", shell), entry)
	default:
		return managed.Key(entry)
	}
}

// aliasEntry returns the startup line that defines an alias in shell. The value
// is quoted, so the shell reads it as text and runs it only when the alias is
// used.
func aliasEntry(shell, name, value string) (string, error) {
	if shell == PowerShell {
		return managed.PowerShellAlias(name, value)
	}
	if shell == "fish" {
		// fish's own alias builds a function and runs its text, so a value such
		// as "a; end; b" would run b at startup. abbr keeps the value as text.
		// Without -g, fish before 3.6 saves it for good, outside this file.
		return fmt.Sprintf("abbr -a -g -- %s '%s'", name, strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)), nil
	}
	return fmt.Sprintf("alias %s='%s'", name, strings.ReplaceAll(value, `'`, `'\''`)), nil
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
		removed, err := removeActionsInProcess(ctx, *req.Remove)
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
