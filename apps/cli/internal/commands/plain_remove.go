package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var uninstallApplication = func(cmd *cobra.Command, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) (sdk.Response, error) {
	opt := app.SelectedOption()
	legacy := app.ToLegacyAppConfig()
	if err := checkInlineRemoval(cmd.Context(), app, settings, false); err != nil {
		return sdk.Response{}, err
	}
	if opt.Provider == types.InstallMethodConfig {
		return sdk.Response{}, nil // the caller takes back its files and hooks
	}
	if opt.Provider == "script" {
		return sdk.Response{}, removeScriptApplication(cmd.Context(), settings, legacy)
	}
	ctx := installers.WithItemScope(cmd.Context(), opt.Scope)
	installer := getUninstallInstaller(ctx, opt.Provider)
	resp, err := uninstallConfiguredApplication(ctx, legacy, installer, repo, false)
	printUninstallChanges(cmd.OutOrStdout(), resp)
	return resp, err
}

// installedInlineApplication returns app with the install option it was installed
// through, which can differ from the default one. The definition saved by the
// install names the installed packages, but an uninstall command in the config
// file wins, so that a broken one can be fixed there.
func installedInlineApplication(repo types.Repository, app types.CrossPlatformApp) (types.CrossPlatformApp, error) {
	installed, err := channels.InstalledDefinition(repo, app)
	if err != nil {
		return types.CrossPlatformApp{}, err
	}
	current, err := app.WithChannel(installed.SelectedChannel())
	if err == nil && runsUninstallCommand(current) && current.ToLegacyAppConfig().UninstallCommand != "" {
		return current, nil
	}
	return installed, nil
}

// runsUninstallCommand reports whether removing app runs its own uninstall
// command rather than a provider plugin.
func runsUninstallCommand(app types.CrossPlatformApp) bool {
	provider := app.SelectedOption().Provider
	return provider == "script" || providers.Policy(provider).ScriptDownload
}

// checkInlineRemoval reports why app can't be uninstalled on this host. The
// installers must be prepared first, except for a dry run, which doesn't check
// for them.
func checkInlineRemoval(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings, dryRun bool) error {
	legacy := app.ToLegacyAppConfig()
	if err := validateExplicitRemoval(legacy); err != nil {
		return err
	}
	provider := app.SelectedOption().Provider
	if provider == types.InstallMethodConfig {
		return nil
	}
	if provider == "script" {
		return installers.CheckScriptCommand(settings, app.Name, legacy.UninstallCommand)
	}
	if provider == "" {
		return fmt.Errorf("%s has no install option for this platform", app.Name)
	}
	if dryRun || runsUninstallCommand(app) || installers.GetInstaller(ctx, provider) != nil {
		return nil
	}
	return fmt.Errorf("install method %q is not supported on this platform", provider)
}

// inlineDefinitions returns the apps that the config file defines inline. Its
// entries that only name an app aren't definitions.
func inlineDefinitions() ([]types.CrossPlatformApp, error) {
	data, err := yaml.Marshal(config.ApplicationsList())
	if err != nil {
		return nil, fmt.Errorf("invalid applications: %w", err)
	}
	var entries []yaml.Node
	if err := yaml.Unmarshal(data, &entries); err != nil {
		return nil, agentapi.ConfigError(fmt.Errorf("applications must be a list: %w", err))
	}
	var apps []types.CrossPlatformApp
	for _, entry := range entries {
		if entry.Kind != yaml.MappingNode {
			continue
		}
		var app types.CrossPlatformApp
		if err := entry.Decode(&app); err != nil {
			return nil, agentapi.ConfigError(fmt.Errorf("invalid application definition: %w", err))
		}
		apps = append(apps, app)
	}
	return apps, nil
}

// findInlineDefinition finds the definition of exactly name. The last one wins,
// as it does for install.
func findInlineDefinition(apps []types.CrossPlatformApp, name string) (types.CrossPlatformApp, bool) {
	for _, app := range slices.Backward(apps) {
		if normalizeInstallLookup(app.Name) == normalizeInstallLookup(name) {
			return app, true
		}
	}
	return types.CrossPlatformApp{}, false
}

// findInlineApplication finds an app defined inline in a config file, or kept
// from an earlier install of one. An inline definition wins over the bundled
// app of the same name, as it does for install. Other bundled apps aren't
// inline: they keep the regular removal flow (backups).
func findInlineApplication(cmd *cobra.Command, name string, settings config.CrossPlatformSettings, repo types.Repository) (types.CrossPlatformApp, bool, error) {
	definitions, err := inlineDefinitions()
	if err != nil {
		return types.CrossPlatformApp{}, false, err
	}
	app, inline := findInlineDefinition(definitions, name)
	if !inline {
		if bundled, err := resolveAppsByName(settings, []string{name}); err == nil {
			// name can be another spelling of the bundled app's name.
			if app, inline = findInlineDefinition(definitions, bundled[0].Name); !inline {
				return types.CrossPlatformApp{}, false, nil
			}
		}
	}
	_, merged, present, err := configuredApplications(cmd.Context(), settings)
	if err != nil {
		return types.CrossPlatformApp{}, false, err
	}
	if inline {
		return app, true, nil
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
	if err := json.Unmarshal([]byte(data), &app); err != nil {
		return types.CrossPlatformApp{}, false, fmt.Errorf("invalid installed definition for %s: %w", name, err)
	}
	return app, true, nil
}

// removeInlineApplication uninstalls app and clears its tracking records.
func removeInlineApplication(cmd *cobra.Command, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) error {
	units, err := stopUserUnits(cmd.Context(), app.Name, nil, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	resp, err := uninstallApplication(cmd, app, settings, repo)
	restart := false
	if app.SelectedOption().IsVisualStudio() {
		restart, err = installers.StudioChange(resp, app.Name, err)
	}
	if err != nil {
		if outcome := tui.ChangeFailure(err); outcome != tui.OutcomeFailed {
			fmt.Fprintln(cmd.OutOrStdout(), outcome.FailureMessage(app.Name, err))
		}
		return fmt.Errorf("failed to remove %s: %w", app.Name, joinRestart(cmd.Context(), app.Name, units, err))
	}
	if err := undoUserFiles(cmd.Context(), repo, settings, app.ToLegacyAppConfig(), cmd.OutOrStdout()); err != nil {
		return fmt.Errorf("%s is uninstalled, but its files were not cleaned up; fix the problem, then run the command again: %w", app.Name, err)
	}
	if err := clearUninstallRecords(repo, app.Name); err != nil {
		return err
	}
	if err := forgetUserFiles(app.Name); err != nil {
		return err
	}
	if uninstallResponseAllAbsent(resp) && !uninstallResponseRemovedNonPackage(resp) {
		fmt.Fprintf(cmd.OutOrStdout(), "%s was not installed (cleared installation records)\n", app.Name)
		return nil
	}
	if restart {
		fmt.Fprintln(cmd.OutOrStdout(), tui.RestartMessage(app.Name))
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "removed %s\n", app.Name)
	}
	return nil
}
