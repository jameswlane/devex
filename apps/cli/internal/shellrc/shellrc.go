// Package shellrc applies declarative shell actions to the selected shell only.
package shellrc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/hookscope"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const actionsHelperArg = "__devex-shell-actions"

type shellKey struct{}

type actionsRequest struct {
	Init  map[string]string `json:"init,omitempty"`
	Dirs  []string          `json:"dirs,omitempty"`
	Shell string            `json:"shell,omitempty"`
	// Preview asks for the changes without making them.
	Preview bool `json:"preview,omitempty"`
}

// Action is one line ApplyActions puts in a startup file.
type Action struct {
	// Entry is the line; Dir is the PATH directory it adds, empty for shell_init.
	Entry string `json:"entry"`
	Dir   string `json:"dir,omitempty"`
	// Present means the shell already has it, so nothing is written.
	Present bool `json:"present,omitempty"`
}

// Preview lists what ApplyActions would put in File.
type Preview struct {
	File    string   `json:"file"`
	Actions []Action `json:"actions,omitempty"`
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

// Apply replaces the single DevEx block in path.
func Apply(path string, entries []string) (bool, error) { return managed.Apply(path, entries) }

// Remove removes the single DevEx block in path.
func Remove(path string) (bool, error) { return managed.Remove(path) }

// ApplyActions merges an app's actions with other managed shell entries.
func ApplyActions(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	defer hookscope.Write()()
	user, err := homeowner.InvokingUser()
	if err != nil {
		return false, err
	}
	if user != nil {
		return applyActionsAsUser(ctx, init, dirs)
	}
	return applyActionsInProcess(ctx, init, dirs)
}

// PreviewActions reports what ApplyActions would do for the same user, shell
// and startup file, without changing anything.
func PreviewActions(ctx context.Context, init map[string]string, dirs []string) (Preview, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return Preview{}, err
	}
	if user == nil {
		return previewActionsInProcess(ctx, init, dirs)
	}
	stdout, err := runActionsAsUser(ctx, actionsRequest{Init: init, Dirs: dirs, Preview: true})
	if err != nil {
		return Preview{}, fmt.Errorf("preview shell actions as user: %w", err)
	}
	var preview Preview
	if err := json.Unmarshal(stdout, &preview); err != nil {
		return Preview{}, fmt.Errorf("parse shell actions preview: %w", err)
	}
	return preview, nil
}

func runActionsAsUser(ctx context.Context, req actionsRequest) ([]byte, error) {
	// Forward only an explicit WithShell selection; otherwise let sudo -H -u
	// supply the invoking user's login $SHELL in the child process.
	if shell, ok := ctx.Value(shellKey{}).(string); ok {
		req.Shell = shell
	}
	return homeowner.RunSelf(ctx, actionsHelperArg, req)
}

func applyActionsAsUser(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	stdout, err := runActionsAsUser(ctx, actionsRequest{Init: init, Dirs: dirs})
	if err != nil {
		return false, fmt.Errorf("apply shell actions as user: %w", err)
	}
	changed, err := strconv.ParseBool(strings.TrimSpace(string(stdout)))
	if err != nil {
		return false, fmt.Errorf("parse shell actions helper result %q: %w", strings.TrimSpace(string(stdout)), err)
	}
	return changed, nil
}

// RunActionsHelper handles the private subprocess entry point for applying
// shell actions as the invoking user before normal CLI initialization.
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
	if req.Shell != "" {
		ctx = WithShell(ctx, req.Shell)
	}
	var result any
	var err error
	if req.Preview {
		result, err = previewActionsInProcess(ctx, req.Init, req.Dirs)
	} else {
		result, err = applyActionsInProcess(ctx, req.Init, req.Dirs)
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

func applyActionsInProcess(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	plan, err := planActions(ctx, init, dirs)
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
func previewActionsInProcess(ctx context.Context, init map[string]string, dirs []string) (Preview, error) {
	plan, err := planActions(ctx, init, dirs)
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
func planActions(ctx context.Context, init map[string]string, dirs []string) (Preview, error) {
	shell := SelectedShell(ctx)
	home, err := os.UserHomeDir()
	if err != nil {
		return Preview{}, err
	}
	var plan Preview
	switch shell {
	case "bash":
		plan.File = filepath.Join(home, ".bashrc")
	case "zsh":
		plan.File = filepath.Join(home, ".zshrc")
	case "fish":
		plan.File = filepath.Join(home, ".config", "fish", "config.fish")
	default:
		return Preview{}, fmt.Errorf("cannot apply shell actions: unsupported or unset shell %q", shell)
	}
	if line := init[shell]; line != "" {
		plan.Actions = append(plan.Actions, Action{Entry: line})
	}
	content, err := os.ReadFile(plan.File)
	if err != nil && !os.IsNotExist(err) {
		return Preview{}, err
	}
	for _, dir := range dirs {
		expanded := strings.ReplaceAll(strings.ReplaceAll(dir, "${HOME}", home), "$HOME", home)
		if strings.HasPrefix(expanded, "~/") {
			expanded = filepath.Join(home, strings.TrimPrefix(expanded, "~/"))
		}
		if managed.HasPath(string(content), dir) {
			plan.Actions = append(plan.Actions, Action{Dir: dir, Present: true})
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
