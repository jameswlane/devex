package utils

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ErrWindowsSudoUnsupported is returned when a command or shell hook invokes
// sudo on Windows, where DevEx must never run C:\Windows\System32\sudo.exe.
var ErrWindowsSudoUnsupported = errors.New("sudo is not supported on Windows. Open a terminal with Run as administrator for system operations")

// CheckWindowsSudo rejects a command that invokes sudo when running on Windows.
func CheckWindowsSudo(command string) error {
	if runtime.GOOS == "windows" && types.CommandInvokesSudo(command) {
		return ErrWindowsSudoUnsupported
	}
	return nil
}

// InstallHookPrivilege keeps legacy hooks in user scope and rejects typos before
// execution. Explicit system hooks use the same adapter as package operations.
func InstallHookPrivilege(command types.InstallCommand) (sdk.OperationPrivilege, error) {
	if err := command.Validate(); err != nil {
		return sdk.OperationPrivilege{}, err
	}
	scope := sdk.OperationScope(command.Scope)
	if scope == "" {
		scope = sdk.ScopeUser
	}
	if scope != sdk.ScopeUser && scope != sdk.ScopeSystem {
		return sdk.OperationPrivilege{}, fmt.Errorf("invalid install hook scope %q: use user or system", command.Scope)
	}
	if scope == sdk.ScopeSystem && (command.Shell == "" || command.Copy != nil || command.Sleep != 0 || command.SystemdUser != nil || command.HasShellActions()) {
		return sdk.OperationPrivilege{}, fmt.Errorf("system install hooks require a shell command only; use separate user hooks for copies, shell actions, systemd_user or delays")
	}
	return sdk.OperationPrivilege{Scope: scope}, nil
}

// WindowsHookScope checks the shell steps that run through the Windows
// privilege adapter. File copies, delays and startup edits need no shell.
func WindowsHookScope(hooks types.Hooks, pkg sdk.OperationScope) (sdk.OperationScope, error) {
	var scope sdk.OperationScope
	for _, stage := range [][]types.InstallCommand{hooks.PreInstall, hooks.PostInstall} {
		for _, hook := range stage {
			if hook.Shell == "" {
				continue
			}
			if types.CommandInvokesSudo(hook.Shell) {
				return "", ErrWindowsSudoUnsupported
			}
			priv, err := InstallHookPrivilege(hook)
			if err != nil {
				return "", err
			}
			if scope != "" && scope != priv.Scope {
				return "", errors.New("user and system shell hooks require different Windows terminals. Configure all shell hooks with the same scope")
			}
			scope = priv.Scope
		}
	}
	if scope == "" {
		return "", nil
	}
	if pkg != "" && scope != pkg {
		return scope, fmt.Errorf("the %s package and %s shell hook require different Windows terminals. Configure the package and shell hooks with matching scopes or remove the hook", pkg, scope)
	}
	if _, err := exec.LookPath("bash"); err != nil {
		if scope == sdk.ScopeSystem {
			return scope, errors.New("system shell hooks require bash on PATH in a terminal opened with Run as administrator")
		}
		return scope, errors.New("shell hooks on Windows require bash on PATH. Open Git Bash or add bash to PATH before installing")
	}
	return scope, nil
}

func WindowsHookTerminal(scope sdk.OperationScope, elevated bool) error {
	switch {
	case scope == sdk.ScopeSystem && !elevated:
		return errors.New("system shell hooks require a terminal opened with Run as administrator")
	case scope == sdk.ScopeUser && elevated:
		return errors.New("user shell hooks require a regular terminal running as the intended user")
	}
	return nil
}

// InstallHookPolicy applies the configured validator and application overrides to
// the original script, before adding execution wrappers or resolving privileges.
type InstallHookPolicy struct {
	Validator *security.CommandValidator
	AppName   string
}

// HookPolicyError identifies a rejected script, separately from an optional hook's
// runtime failure. Callers must surface policy rejections to the user.
type HookPolicyError struct {
	AppName string
	Err     error
}

func (e *HookPolicyError) Error() string {
	return fmt.Sprintf("install hook policy rejected shell for app %q: %v; review the hook and security.yaml level or app_overrides before retrying", e.AppName, e.Err)
}

func (e *HookPolicyError) Unwrap() error { return e.Err }

// Check reports whether the policy lets command run, without running it, and
// returns the privilege it runs with.
func (policy InstallHookPolicy) Check(command types.InstallCommand) (sdk.OperationPrivilege, error) {
	privilege, err := InstallHookPrivilege(command)
	if err != nil {
		return privilege, err
	}
	orgPolicy, err := security.LoadOrgPolicy("")
	if err != nil {
		return privilege, err
	}
	if policy.Validator == nil {
		policy.Validator = security.NewCommandValidatorWithConfig(security.SecurityLevelModerate, nil).WithOrgPolicy(orgPolicy)
	}
	// The rules see the command as it is written and with the words that run.
	for _, shell := range []string{command.Shell, types.NormalizeCommand(command.Shell)} {
		if err := orgPolicy.CheckHook(shell, privilege.Scope); err != nil {
			return privilege, &HookPolicyError{AppName: policy.AppName, Err: err}
		}
	}
	if err := policy.Validator.ValidateCommandForApp(command.Shell, policy.AppName); err != nil {
		return privilege, &HookPolicyError{AppName: policy.AppName, Err: err}
	}
	return privilege, nil
}

// ExecInstallHookWithContext resolves the invoking account before elevation and
// passes identity through the SDK, never interpolated shell text. Bash expands
// variables in the target account environment; the script stays one argv value.
func ExecInstallHookWithContext(ctx context.Context, command types.InstallCommand, policies ...InstallHookPolicy) (string, error) {
	policy := InstallHookPolicy{}
	if len(policies) > 0 {
		policy = policies[0]
	}
	privilege, err := policy.Check(command)
	if err != nil {
		return "", err
	}
	if err := CheckWindowsSudo(command.Shell); err != nil {
		return "", err
	}
	userPlan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "install-hook",
	})
	if err != nil {
		return "", fmt.Errorf("resolve install hook invoking user: %w", err)
	}
	privilege.User = userPlan.IntendedUser
	var output string
	err = guardHookScope(userPlan.IntendedUser.HomeDir, policy.AppName, func() (runErr error) {
		switch {
		case privilege.Scope == sdk.ScopeUser:
			output, runErr = ExecOperationWithContext(ctx, privilege, "bash", "-c", NonInteractiveSudoShell(command.Shell))
		case runtime.GOOS == "windows":
			var buf bytes.Buffer
			runErr = sdk.RunOperation(ctx, sdk.ExecutionRequest{
				Privilege: privilege, Name: "bash", Args: []string{"-c", command.Shell},
				Env: []string{"DEVEX_INVOKING_USER=" + userPlan.IntendedUser.Username},
			}, sdk.OperationIO{Stdout: &buf, Stderr: &buf})
			output = buf.String()
		default:
			output, runErr = ExecOperationWithContext(ctx, privilege, "env", "DEVEX_INVOKING_USER="+userPlan.IntendedUser.Username, "bash", "-c", NonInteractiveSudoShell(command.Shell))
		}
		return runErr
	})
	return output, err
}

// IsHookRejection reports whether err is a policy, scope, or protected-copy
// rejection, or a systemd_user action on a host without user systemd, which must
// fail the app even when the hook is optional.
func IsHookRejection(err error) bool {
	var policyErr *HookPolicyError
	var scopeErr *HookScopeError
	return errors.As(err, &policyErr) || errors.As(err, &scopeErr) || errors.Is(err, types.ErrProtectedCopy) || errors.Is(err, ErrWindowsSudoUnsupported) || errors.Is(err, systemduser.ErrUnavailable)
}

// NonInteractiveSudoShell prevents catalog shell hooks and pipelines from prompting
// after the setup UI has taken ownership of the terminal.
func NonInteractiveSudoShell(command string) string {
	if runtime.GOOS == "windows" || !types.CommandInvokesSudo(command) {
		return command
	}
	return "sudo() { command sudo -n \"$@\"; }; export -f sudo\n" + command
}

// ApplyShellActions executes only appName's declarative actions, and records what
// they add for its uninstall; shell text is never evaluated here.
func ApplyShellActions(ctx context.Context, appName string, command types.InstallCommand) error {
	if !command.HasShellActions() {
		return nil
	}
	return shellrc.InstallHook(ctx, appName, command)
}

// SystemdUnitSource returns the unit file that the configuration names, with ~ and
// variables meaning the user the unit belongs to.
func SystemdUnitSource(unit types.SystemdUserUnit, user sdk.UserIdentity) string {
	source := unit.Source
	if rest, ok := strings.CutPrefix(source, "~/"); ok {
		source = "$HOME/" + rest
	}
	return ExpandUserPlaceholders(source, user)
}

// ApplySystemdUnit sets up a unit of the user's own systemd for appName as far as
// that is still to do, and returns what it did or, in a dry run, would do.
func ApplySystemdUnit(ctx context.Context, appName string, unit types.SystemdUserUnit, options systemduser.Options) ([]systemduser.Step, error) {
	if err := unit.Validate(); err != nil {
		return nil, err
	}
	want := systemduser.Wanted{Unit: unit.Unit, Enable: unit.Enabled(), Now: unit.Started()}
	if unit.Source != "" {
		plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "install-hooks"})
		if err != nil {
			return nil, err
		}
		source := SystemdUnitSource(unit, *plan.IntendedUser)
		if inputs, ok := execinputs.Pinned(ctx); ok {
			if want.Digest = inputs.Files[source]; want.Digest == "" {
				want.Digest = execinputs.Missing
			}
		}
		if want.Source, err = filepath.Abs(source); err != nil {
			return nil, err
		}
	}
	steps, err := systemduser.Apply(ctx, appName, want, options)
	if err != nil {
		return steps, fmt.Errorf("systemd user unit %s: %w", unit.Unit, err)
	}
	return steps, nil
}
