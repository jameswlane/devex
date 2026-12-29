package commands

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var uninstallApplication = func(cmd *cobra.Command, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) error {
	opt := app.SelectedOption()
	legacy := app.ToLegacyAppConfig()
	if err := checkInlineRemoval(cmd.Context(), app, settings); err != nil {
		return err
	}
	if opt.Provider == "script" {
		return removeScriptApplication(cmd.Context(), settings, legacy)
	}
	installer := installers.GetInstaller(cmd.Context(), opt.Provider)
	resp, err := uninstallConfiguredApplication(cmd.Context(), legacy, installer, repo, false)
	printUninstallChanges(cmd.OutOrStdout(), resp)
	return err
}

// checkInlineRemoval reports why app can't be uninstalled on this host. The
// installers must be prepared first.
func checkInlineRemoval(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings) error {
	legacy := app.ToLegacyAppConfig()
	if err := validateExplicitRemoval(legacy); err != nil {
		return err
	}
	provider := app.SelectedOption().Provider
	if provider == "script" {
		return installers.CheckScriptCommand(settings, app.Name, legacy.UninstallCommand)
	}
	if providers.Policy(provider).ScriptDownload || installers.GetInstaller(ctx, provider) != nil {
		return nil
	}
	if provider == "" {
		return fmt.Errorf("%s has no install option for this platform", app.Name)
	}
	return fmt.Errorf("install method %q is not supported on this platform", provider)
}

// findInlineApplication finds an app defined inline in a config file, or kept
// from an earlier install of one. Bundled apps aren't inline: they keep the
// regular removal flow (backups, cascade).
func findInlineApplication(cmd *cobra.Command, name string, settings config.CrossPlatformSettings, repo types.Repository) (types.CrossPlatformApp, bool, error) {
	if _, err := resolveAppsByName(settings, []string{name}); err == nil {
		return types.CrossPlatformApp{}, false, nil
	}
	_, merged, present, err := configuredApplications(cmd.Context(), settings)
	if err != nil {
		return types.CrossPlatformApp{}, false, err
	}
	var lookupErr error
	if present {
		apps, err := resolveAppsByName(merged, []string{name})
		if err == nil {
			return apps[0], true, nil
		}
		lookupErr = err
	}
	// Keep the installed definition so removal can outlive the config file it came from.
	data, err := repo.Get("installed-app-definition:" + normalizeInstallLookup(name))
	if err != nil || data == "" {
		return types.CrossPlatformApp{}, false, lookupErr
	}
	var app types.CrossPlatformApp
	if err := json.Unmarshal([]byte(data), &app); err != nil {
		return types.CrossPlatformApp{}, false, fmt.Errorf("invalid installed definition for %s: %w", name, err)
	}
	return app, true, nil
}

// removeInlineApplication uninstalls app and clears its tracking records.
func removeInlineApplication(cmd *cobra.Command, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) error {
	if err := uninstallApplication(cmd, app, settings, repo); err != nil {
		return fmt.Errorf("failed to remove %s: %w", app.Name, err)
	}
	if err := undoUserFiles(cmd.Context(), repo, settings, app.ToLegacyAppConfig(), cmd.OutOrStdout()); err != nil {
		return fmt.Errorf("%s is uninstalled, but its files were not cleaned up; fix the problem, then run the command again: %w", app.Name, err)
	}
	if err := repo.DeleteApp(app.Name); err != nil {
		return err
	}
	if err := repo.Set("installed-app-definition:"+normalizeInstallLookup(app.Name), ""); err != nil {
		return err
	}
	if err := repo.Set(inventory.ReceiptKey(app.Name), ""); err != nil {
		return err
	}
	if err := tui.ClearLifecycle(repo, app.Name); err != nil {
		return err
	}
	if err := configfiles.Forget(app.Name); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", app.Name)
	return nil
}
