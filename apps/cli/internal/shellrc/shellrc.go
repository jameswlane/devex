// Package shellrc applies declarative shell actions to the selected shell only.
package shellrc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

func applyActionsAsUser(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	req := actionsRequest{Init: init, Dirs: dirs}
	// Forward only an explicit WithShell selection; otherwise let sudo -H -u
	// supply the invoking user's login $SHELL in the child process.
	if shell, ok := ctx.Value(shellKey{}).(string); ok {
		req.Shell = shell
	}
	stdout, err := homeowner.RunSelf(ctx, actionsHelperArg, req)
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
	changed, err := applyActionsInProcess(ctx, req.Init, req.Dirs)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	if _, err := fmt.Fprintf(stdout, "%t\n", changed); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	return true, nil
}

func applyActionsInProcess(ctx context.Context, init map[string]string, dirs []string) (bool, error) {
	shell := SelectedShell(ctx)
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	var path string
	switch shell {
	case "bash":
		path = filepath.Join(home, ".bashrc")
	case "zsh":
		path = filepath.Join(home, ".zshrc")
	case "fish":
		path = filepath.Join(home, ".config", "fish", "config.fish")
	default:
		return false, fmt.Errorf("cannot apply shell actions: unsupported or unset shell %q", shell)
	}
	var entries []string
	if line := init[shell]; line != "" {
		entries = append(entries, line)
	}
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	for _, dir := range dirs {
		expanded := strings.ReplaceAll(strings.ReplaceAll(dir, "${HOME}", home), "$HOME", home)
		if strings.HasPrefix(expanded, "~/") {
			expanded = filepath.Join(home, strings.TrimPrefix(expanded, "~/"))
		}
		if managed.HasPath(string(content), dir) {
			continue
		}
		entry, err := managed.PathEntry(shell, dir)
		if err != nil {
			return false, err
		}
		// Retain an existing guard after this shell has put its directory on PATH.
		if !strings.Contains(string(content), entry) {
			present := false
			for _, current := range filepath.SplitList(os.Getenv("PATH")) {
				if current == expanded {
					present = true
					break
				}
			}
			if present {
				continue
			}
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return false, nil
	}
	return managed.Merge(path, entries)
}
