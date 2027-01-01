package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type channelSwitchPlan struct {
	App        types.CrossPlatformApp
	OldChannel string
	NewChannel string
	OldConfig  types.AppConfig
	CanRemove  bool
	Reason     string
}

// detectChannelSwitch reports whether installing app would switch away from a
// different channel recorded in repo for the same application.
func detectChannelSwitch(repo types.Repository, app types.CrossPlatformApp) (channelSwitchPlan, bool) {
	if repo == nil {
		return channelSwitchPlan{}, false
	}
	newChannel := app.SelectedChannel()
	if newChannel == "" {
		return channelSwitchPlan{}, false
	}

	receipt, hasReceipt := inventory.ReadReceipt(repo, app.Name)
	var savedDef types.CrossPlatformApp
	if data, err := repo.Get("installed-app-definition:" + normalizeInstallLookup(app.Name)); err == nil && data != "" {
		if json.Unmarshal([]byte(data), &savedDef) != nil {
			savedDef = types.CrossPlatformApp{}
		}
	}
	tracked, _ := repo.GetApp(app.Name)

	// The same decision install selection and refusal checks use.
	oldChannel := channels.InstalledChannelForApp(repo, app)

	if oldChannel == "" || strings.EqualFold(oldChannel, newChannel) {
		return channelSwitchPlan{}, false
	}

	plan := channelSwitchPlan{
		App:        app,
		OldChannel: oldChannel,
		NewChannel: newChannel,
	}

	var oldCfg types.AppConfig
	foundOld := false
	if savedDef.Name != "" {
		if hasReceipt {
			if matched, ok := matchCrossPlatformAppToReceipt(savedDef, receipt); ok {
				oldCfg = matched.ToLegacyAppConfig()
				foundOld = true
			}
		} else if strings.EqualFold(savedDef.SelectedChannel(), oldChannel) {
			oldCfg = savedDef.ToLegacyAppConfig()
			foundOld = true
		}
	}
	// A tracked record that matches the receipt names what was installed;
	// the catalog's version of the old channel is only the fallback.
	if !foundOld && tracked != nil && tracked.InstallMethod != "" && hasReceipt && appConfigMatchesReceipt(*tracked, receipt) {
		oldCfg = *tracked
		foundOld = true
	}
	// Without a receipt, the tracked record is what the old channel was read
	// from, so it names the installed packages better than today's catalog.
	if !foundOld && !hasReceipt && tracked != nil && tracked.InstallMethod != "" {
		oldCfg = *tracked
		foundOld = true
	}
	if !foundOld {
		if oldCross, err := app.WithChannel(oldChannel); err == nil {
			oldCfg = oldCross.ToLegacyAppConfig()
			foundOld = true
		}
	}

	if !foundOld {
		plan.Reason = fmt.Sprintf("no uninstall definition is available for channel %q", oldChannel)
		return plan, true
	}
	plan.OldConfig = oldCfg

	if err := validateExplicitRemoval(oldCfg); err != nil {
		plan.Reason = err.Error()
		return plan, true
	}
	if oldCfg.InstallMethod == types.InstallMethodConfig {
		plan.CanRemove = true
		return plan, true
	}
	if oldCfg.InstallMethod == "" || (!providers.Policy(oldCfg.InstallMethod).ScriptDownload && strings.TrimSpace(oldCfg.UninstallCommand) == "" && strings.TrimSpace(oldCfg.PackageQueryCommand()) == "") {
		plan.Reason = fmt.Sprintf("channel %q has no uninstall command configured", oldChannel)
		return plan, true
	}
	plan.CanRemove = true
	return plan, true
}

func matchCrossPlatformAppToReceipt(def types.CrossPlatformApp, receipt inventory.Receipt) (types.CrossPlatformApp, bool) {
	return tui.MatchAppToReceipt(def, receipt)
}

func appConfigMatchesReceipt(cfg types.AppConfig, receipt inventory.Receipt) bool {
	return tui.AppConfigMatchesReceipt(cfg, receipt)
}

type channelSwitchRun struct {
	settings config.CrossPlatformSettings
	removed  []channelSwitchPlan
}

func (plan channelSwitchPlan) kept(settings config.CrossPlatformSettings, err error) tui.AppResult {
	reason := fmt.Errorf("kept %s on channel %s: %s", plan.App.Name, plan.OldChannel, plan.reason(settings, err))
	return tui.AppResult{Name: plan.App.Name, Outcome: tui.OutcomeFailed, Err: reason}
}

func (plan channelSwitchPlan) check(ctx context.Context, settings config.CrossPlatformSettings, preview bool, plugins *bootstrap.PreviewPlugins) error {
	cfg := plan.OldConfig
	switch {
	case !plan.CanRemove:
		return fmt.Errorf("cannot switch to channel %s: %s", plan.NewChannel, plan.Reason)
	case cfg.InstallMethod == types.InstallMethodConfig:
		// It installed no package to remove.
	case cfg.InstallMethod == "script":
		if err := installers.CheckScriptCommand(settings, cfg.Name, cfg.UninstallCommand); err != nil {
			return fmt.Errorf("cannot switch to channel %s: uninstall command refused: %w", plan.NewChannel, err)
		}
	case !preview && !providers.Policy(cfg.InstallMethod).ScriptDownload:
		if getUninstallInstaller(ctx, cfg.InstallMethod) == nil {
			return fmt.Errorf("cannot switch to channel %s: no uninstall support for %q", plan.NewChannel, cfg.InstallMethod)
		}
	}
	if err := plan.checkDesktopData(); err != nil {
		return err
	}
	if err := installers.CheckChannelInstall(ctx, plan.App, cfg.Packages, settings, preview, plugins); err != nil {
		return fmt.Errorf("channel %s can't be installed here: %w", plan.NewChannel, err)
	}
	return nil
}

func (plan channelSwitchPlan) checkDesktopData() error {
	data := desktopData(plan.OldConfig)
	if data == "" {
		return nil
	}
	return fmt.Errorf("removing Docker Desktop also deletes its images, containers and volumes (in %s). To keep this copy, set 'docker: %s' under channels. To switch, back up what you need and run 'devex uninstall --app Docker --remove-docker-data' first", data, plan.OldChannel)
}

func (plan channelSwitchPlan) reason(settings config.CrossPlatformSettings, err error) string {
	return state.AuditRedactor([]any{plan.App, plan.OldConfig, settings.Plugins})(err.Error())
}

func (plan channelSwitchPlan) preview(ctx context.Context, out io.Writer, repo types.Repository, settings config.CrossPlatformSettings, plugins *bootstrap.PreviewPlugins, hooks *tui.HookPreview) bool {
	note := ""
	err := plan.check(ctx, settings, true, plugins)
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, bootstrap.ErrPluginNotInstalled) {
		note = "; couldn't check this channel because its plugin is unavailable"
	} else if err != nil {
		fmt.Fprintf(out, "Would keep %s on channel %s: %s\n", plan.App.Name, plan.OldChannel, plan.reason(settings, err))
		return false
	}
	fmt.Fprintf(out, "Would switch %s from channel %s to %s (would uninstall %s channel first, then install via %s%s)\n", plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldChannel, plan.NewChannel, note)
	removed, err := takeShellActions(ctx, repo, settings, plan.OldConfig, nil, true, out)
	if err != nil {
		fmt.Fprintf(out, "Warning: the shell startup lines of the old channel would not be removed: %v\n", err)
	}
	hooks.Remove(removed)
	steps, _, err := systemduser.Deactivate(ctx, plan.App.Name, systemduser.RetireOptions{}, systemduser.Options{Dry: true})
	printUnitSteps(out, steps, true)
	if err != nil {
		fmt.Fprintf(out, "Warning: the systemd user units of the old channel would not be stopped: %v\n", err)
	}
	hooks.Deactivate(plan.App.Name)
	return true
}

func uninstallChannel(ctx context.Context, settings config.CrossPlatformSettings, oldCfg types.AppConfig, repo types.Repository) error {
	if oldCfg.InstallMethod == types.InstallMethodConfig {
		return nil
	}
	if oldCfg.InstallMethod == "script" {
		return removeScriptApplication(ctx, settings, oldCfg)
	}
	ctx = installers.WithItemScope(ctx, oldCfg.InstallScope)
	var installer types.BaseInstaller
	if !providers.Policy(oldCfg.InstallMethod).ScriptDownload {
		installer = getUninstallInstaller(ctx, oldCfg.InstallMethod)
		if installer == nil {
			return fmt.Errorf("no uninstall handler is available for install method %q", oldCfg.InstallMethod)
		}
	}
	_, err := uninstallConfiguredApplication(ctx, oldCfg, installer, repo, false)
	return err
}

func (run *channelSwitchRun) switchUninstallOldChannel(ctx context.Context, out io.Writer, plan channelSwitchPlan, repo types.Repository) error {
	oldCfg := plan.OldConfig
	// Their files stay until the new channel is installed, which may use them.
	units, err := stopUserUnits(ctx, oldCfg.Name, nil, out)
	if err == nil {
		if err = uninstallChannel(ctx, run.settings, oldCfg, repo); err != nil {
			err = joinRestart(ctx, oldCfg.Name, units, err)
		}
	}
	if err != nil {
		return fmt.Errorf("cannot switch %s from channel %s to %s: uninstalling %s channel failed: %s; run 'devex uninstall --app %q' first", plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldChannel, plan.reason(run.settings, err), plan.App.Name)
	}
	run.removed = append(run.removed, plan)
	if err := removeShellActions(ctx, repo, run.settings, oldCfg, nil, false, out); err != nil {
		fmt.Fprintf(out, "Warning: the shell startup lines of the old channel were not removed: %v\n", err)
	}
	if err := clearUninstallRecords(repo, oldCfg.Name); err != nil {
		return fmt.Errorf("the %s version of %s was removed, but DevEx's record of it wasn't: %w", plan.OldChannel, plan.App.Name, err)
	}
	return tui.RecordChannelRemoval(repo, oldCfg.Name)
}

// Check every switch before the first removal. Only apps that pass both
// phases reach package batching, hooks and registration.
func (run *channelSwitchRun) prepareChannelSwitches(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository) error {
	var plans []channelSwitchPlan
	var failures tui.PreparationErrors
	for _, app := range apps {
		plan, switching := detectChannelSwitch(repo, app)
		if !switching {
			continue
		}
		err := plan.check(ctx, run.settings, false, nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failures = append(failures, plan.kept(run.settings, err))
			continue
		}
		plans = append(plans, plan)
	}
	return run.removeAuthorizedChannels(ctx, out, repo, plans, failures)
}

// Ask for sudo while every old version is still installed, and only once.
func (run *channelSwitchRun) removeAuthorizedChannels(ctx context.Context, out io.Writer, repo types.Repository, plans []channelSwitchPlan, failures tui.PreparationErrors) error {
	var authorized []channelSwitchPlan
	ask := interaction.IsInteractiveMode()
	for _, plan := range plans {
		err := authorizeApplicationInstall(ctx, []types.CrossPlatformApp{plan.App}, ask)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			ask = false
			reason := fmt.Errorf("channel %s can't be installed here: %w", plan.NewChannel, err)
			failures = append(failures, plan.kept(run.settings, reason))
			continue
		}
		authorized = append(authorized, plan)
	}
	if len(authorized) > 0 {
		keepawake.Start(ctx)
	}
	for _, plan := range authorized {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Docker Desktop can have started while another application asked for rights.
		if err := plan.checkDesktopData(); err != nil {
			failures = append(failures, plan.kept(run.settings, err))
			continue
		}
		fmt.Fprintf(out, "Switching %s from channel %s to %s: uninstalling %s channel first...\n", plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldChannel)
		err := run.switchUninstallOldChannel(ctx, out, plan, repo)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failures = append(failures, tui.AppResult{Name: plan.App.Name, Outcome: tui.OutcomeFailed, Err: err})
		}
	}
	if len(failures) > 0 {
		return failures
	}
	return ctx.Err()
}

func (run *channelSwitchRun) report(out io.Writer, repo types.Repository) {
	for _, plan := range run.removed {
		name := plan.App.Name
		// A record that still names the old channel is one that couldn't be cleared.
		if tracked, _ := repo.GetApp(name); tracked != nil && !strings.EqualFold(channels.InstalledChannelForApp(repo, plan.App), plan.OldChannel) {
			continue
		}
		fmt.Fprintf(out, "%s isn't installed now: its %s version was removed, and installing it through %s didn't finish.\n", name, plan.OldChannel, plan.NewChannel)
		if _, err := plan.App.WithChannel(plan.OldChannel); err != nil {
			fmt.Fprintf(out, "First put channel %s back in the configuration for %s.\n", plan.OldChannel, name)
		}
		command := recoveryCommand(name, plan.OldChannel)
		fmt.Fprintf(out, "To bring the %s version back: %s\n", plan.OldChannel, command)
	}
}

func recoveryCommand(name, channel string) string {
	command := "devex install"
	if !strings.HasPrefix(name, "-") {
		command += " " + tui.InstallArg(name)
	}
	command += " --channel " + tui.InstallArg(channel)
	if path := viper.GetString("config"); path != "" {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		command += " --config " + tui.InstallArg(path)
	}
	if strings.HasPrefix(name, "-") {
		separator := "--"
		if types.CatalogOS() == "windows" {
			separator = tui.PowerShellQuote(separator)
		}
		command += " " + separator + " " + tui.InstallArg(name)
	}
	return command
}
