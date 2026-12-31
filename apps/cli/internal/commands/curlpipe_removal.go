package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// curlpipeRemovalOS defaults to runtime.GOOS; tests override it via
// setCurlpipeRemovalOSForTesting.
var curlpipeRemovalOS = runtime.GOOS

func setCurlpipeRemovalOSForTesting(goos string) func() {
	previous := curlpipeRemovalOS
	curlpipeRemovalOS = goos
	return func() { curlpipeRemovalOS = previous }
}

// validateExplicitRemoval refuses removal of a script or plugin-step install
// with no uninstall_command: neither has a package to remove, and falling back
// to the install command would run the installer again.
func validateExplicitRemoval(app types.AppConfig) error {
	if strings.TrimSpace(app.InstallMethod) == "" {
		// Callers report a missing install method themselves.
		return nil
	}
	policy := providers.Policy(app.InstallMethod)
	if !policy.Known {
		return providers.MissingPolicyError(app.InstallMethod)
	}
	if (policy.ScriptDownload || app.InstallMethod == "script" || app.InstallMethod == types.InstallMethodPlugin) && strings.TrimSpace(app.UninstallCommand) == "" {
		return &sdk.ManualRemovalRequiredError{Applications: []string{app.Name}}
	}
	if app.InstallMethod == types.InstallMethodPlugin {
		if err := types.CheckInstallCommandSyntax(app.InstallMethod, app.UninstallCommand); err != nil {
			return fmt.Errorf("uninstall command for %s: %w", app.Name, err)
		}
	}
	return nil
}

// removeScriptApplication runs a script option's uninstall_command, which the
// caller has checked with validateExplicitRemoval, in the CLI's own shell under
// the configured command policy, as its install command runs; no
// package-manager-script plugin exists.
func removeScriptApplication(ctx context.Context, settings config.CrossPlatformSettings, app types.AppConfig) error {
	if err := installers.RunScriptCommand(ctx, settings, app.Name, app.UninstallCommand); err != nil {
		return fmt.Errorf("uninstall command for %s failed: %w", app.Name, err)
	}
	return nil
}

// providerItemQuerier is implemented by plugin installers that probe an app
// using its raw provider section without the CLI inspecting any fields.
type providerItemQuerier interface {
	IsInstalledItem(appName string, providerConfig map[string]any) (bool, error)
}

// providerItemRemover is implemented by plugin installers that uninstall an app
// using its raw provider section without the CLI inspecting any fields.
type providerItemRemover interface {
	UninstallItem(ctx context.Context, appName string, providerConfig map[string]any) (sdk.Response, error)
}

// windowsPowerShellModulePathReset replaces an inherited PSModulePath with the
// machine value before a curlpipe uninstall command runs in powershell.exe.
const windowsPowerShellModulePathReset = "$env:PSModulePath = [Environment]::GetEnvironmentVariable('PSModulePath', 'Machine')"

// uninstallConfiguredApplication removes app. keepData is exported to curlpipe
// uninstall shells as DEVEX_UNINSTALL_KEEP_DATA=1 so they can keep user data
// (for example Ollama's model store) when --keep-data is set.
// It returns the plugin response when available so
// callers can report non-package changes and installed state.
func uninstallConfiguredApplication(ctx context.Context, app types.AppConfig, installer types.BaseInstaller, repo types.Repository, keepData bool) (sdk.Response, error) {
	if err := validateExplicitRemoval(app); err != nil {
		return sdk.Response{}, err
	}
	target := newRemovalTarget(ctx, app)
	target.useInstaller(installer)
	return target.uninstall(ctx, installer, repo, keepData)
}

func (target *removalTarget) useInstaller(installer types.BaseInstaller) {
	if _, ok := installer.(providerItemRemover); target.structured && !ok {
		target.structured = false
		target.command = packageRemovalCommand(target.app)
	}
}

type commandRemover interface {
	UninstallCommand(string) (sdk.Response, error)
}

func (target removalTarget) uninstall(ctx context.Context, installer types.BaseInstaller, repo types.Repository, keepData bool) (sdk.Response, error) {
	app := target.app
	if providers.Policy(app.InstallMethod).ScriptDownload {
		// Set or clear it explicitly so a value inherited from the caller's
		// environment never changes what a full uninstall removes.
		command := target.command
		var shell string
		var args []string
		if curlpipeRemovalOS == "windows" {
			if keepData {
				command = "$env:DEVEX_UNINSTALL_KEEP_DATA = '1'\n" + command
			} else {
				command = "Remove-Item Env:DEVEX_UNINSTALL_KEEP_DATA -ErrorAction SilentlyContinue\n" + command
			}
			// A PSModulePath inherited from a PowerShell 7 terminal makes
			// Windows PowerShell load modules it cannot use, so built-in
			// commands such as Remove-Item fail. Use the machine module path.
			command = windowsPowerShellModulePathReset + "\n" + command
			shell = "powershell.exe"
			args = []string{"-NoProfile", "-NonInteractive", "-Command", command}
		} else {
			if keepData {
				command = "export DEVEX_UNINSTALL_KEEP_DATA=1\n" + command
			} else {
				command = "unset DEVEX_UNINSTALL_KEEP_DATA\n" + command
			}
			shell = "sh"
			args = []string{"-c", command}
		}
		// Catalog uninstall commands are shell programs, not package names. Keep
		// quoting, flags and environment expansion intact, without adding sudo.
		if app.InstallScope == "user" {
			// User-scope installs live in the invoking user's home; run removal
			// as that user (with their HOME) even when DevEx is elevated.
			if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, shell, args...); err != nil {
				return sdk.Response{}, fmt.Errorf("uninstall command for %s failed: %w", app.Name, err)
			}
			return sdk.Response{}, nil
		}
		cmd := sdk.NewCommandContext(ctx, shell, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return sdk.Response{}, fmt.Errorf("uninstall command for %s failed: %w", app.Name, err)
		}
		return sdk.Response{}, nil
	}
	if remover, ok := installer.(providerItemRemover); target.structured && ok {
		return remover.UninstallItem(ctx, app.Name, app.ProviderConfig)
	}
	if remover, ok := installer.(commandRemover); ok {
		return remover.UninstallCommand(target.command)
	}
	return sdk.Response{}, installer.Uninstall(target.command, repo)
}

// printUninstallChanges writes each non-package change with action "removed" or
// "skipped" reported by a plugin uninstall response without interpreting
// provider-specific change kinds.
func printUninstallChanges(out io.Writer, resp sdk.Response) {
	if out == nil {
		return
	}
	for _, res := range resp.Results {
		for _, ch := range res.Changes {
			if ch.Kind == "package" {
				continue
			}
			switch ch.Action {
			case "removed":
				fmt.Fprintf(out, "  Removed %s: %s\n", ch.Kind, ch.Name)
			case "skipped":
				if reason, _ := ch.Detail["reason"].(string); reason != "" {
					fmt.Fprintf(out, "  Skipped %s: %s (%s)\n", ch.Kind, ch.Name, reason)
				} else {
					fmt.Fprintf(out, "  Skipped %s: %s\n", ch.Kind, ch.Name)
				}
			}
		}
	}
}

// uninstallResponseRemovedNonPackage reports whether a plugin response removed
// anything other than a package, such as a DevEx-owned apt source or brew tap.
func uninstallResponseRemovedNonPackage(resp sdk.Response) bool {
	for _, res := range resp.Results {
		for _, ch := range res.Changes {
			if ch.Kind != "package" && ch.Action == "removed" {
				return true
			}
		}
	}
	return false
}

// uninstallResponseAllAbsent reports whether a plugin response
// returned at least one result and every result reported StatusNotInstalled.
func uninstallResponseAllAbsent(resp sdk.Response) bool {
	if len(resp.Results) == 0 {
		return false
	}
	for _, res := range resp.Results {
		if res.Status != sdk.StatusNotInstalled {
			return false
		}
	}
	return true
}

// packageRemovalCommand is the command a package-manager installer removes app
// with: its uninstall command, or else the packages it was installed from.
func packageRemovalCommand(app types.AppConfig) string {
	command := strings.TrimSpace(app.WithKindSelector(app.UninstallCommand))
	if command == "" {
		command = strings.TrimSpace(app.PackageQueryCommand())
	}
	return command
}
