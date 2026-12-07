package commands

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// validateCurlpipeRemoval refuses removal of a script or plugin-step install
// with no uninstall_command: neither has a package to remove, and falling back
// to the install command would run the installer again.
func validateCurlpipeRemoval(app types.AppConfig) error {
	if (app.InstallMethod == "curlpipe" || app.InstallMethod == types.InstallMethodPlugin) && strings.TrimSpace(app.UninstallCommand) == "" {
		return &sdk.ManualRemovalRequiredError{Applications: []string{app.Name}}
	}
	return nil
}

// providerItemRemover is implemented by plugin installers that uninstall an app
// using its raw provider section without the CLI inspecting any fields.
type providerItemRemover interface {
	UninstallItem(ctx context.Context, appName string, providerConfig map[string]any) error
}

// uninstallConfiguredApplication removes app. keepData is exported to curlpipe
// uninstall shells as DEVEX_UNINSTALL_KEEP_DATA=1 so they can keep user data
// (for example Ollama's model store) when --keep-data is set.
func uninstallConfiguredApplication(ctx context.Context, app types.AppConfig, installer types.BaseInstaller, repo types.Repository, keepData bool) error {
	if err := validateCurlpipeRemoval(app); err != nil {
		return err
	}
	if app.InstallMethod == "curlpipe" {
		// Set or clear it explicitly so a value inherited from the caller's
		// environment never changes what a full uninstall removes.
		if keepData {
			app.UninstallCommand = "export DEVEX_UNINSTALL_KEEP_DATA=1\n" + app.UninstallCommand
		} else {
			app.UninstallCommand = "unset DEVEX_UNINSTALL_KEEP_DATA\n" + app.UninstallCommand
		}
		// Catalog uninstall commands are shell programs, not package names. Keep
		// quoting, flags and environment expansion intact, without adding sudo.
		if app.InstallScope == "user" {
			// User-scope installs live in the invoking user's home; run removal
			// as that user (with their HOME) even when DevEx is elevated.
			if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "sh", "-c", app.UninstallCommand); err != nil {
				return fmt.Errorf("uninstall command for %s failed: %w", app.Name, err)
			}
			return nil
		}
		cmd := exec.CommandContext(ctx, "sh", "-c", app.UninstallCommand)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("uninstall command for %s failed: %w", app.Name, err)
		}
		return nil
	}
	if app.InstallMethod == "apt" && len(app.ProviderConfig) > 0 {
		if remover, ok := installer.(providerItemRemover); ok {
			return remover.UninstallItem(ctx, app.Name, app.ProviderConfig)
		}
	}
	return installer.Uninstall(packageRemovalCommand(app), repo)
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
