package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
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
	if oldCfg.InstallMethod == "" || (!providers.Policy(oldCfg.InstallMethod).ScriptDownload && strings.TrimSpace(oldCfg.UninstallCommand) == "" && strings.TrimSpace(oldCfg.PackageQueryCommand()) == "") {
		plan.Reason = fmt.Sprintf("channel %q has no uninstall command configured", oldChannel)
		return plan, true
	}
	plan.CanRemove = true
	return plan, true
}

// matchCrossPlatformAppToReceipt returns the channel-selected definition when
// def matches receipt's recorded channel (or legacy manager), and false when
// def belongs to a different channel/manager.
func matchCrossPlatformAppToReceipt(def types.CrossPlatformApp, receipt inventory.Receipt) (types.CrossPlatformApp, bool) {
	if recCh := strings.TrimSpace(receipt.Channel); recCh != "" {
		if strings.EqualFold(def.SelectedChannel(), recCh) {
			return def, true
		}
		if switched, err := def.WithChannel(recCh); err == nil {
			return switched, true
		}
		return types.CrossPlatformApp{}, false
	}
	if recMgr := strings.TrimSpace(receipt.Manager); recMgr != "" && recMgr != "unknown" {
		if strings.EqualFold(def.SelectedOption().Provider, recMgr) {
			return def, true
		}
		if inferred := channels.InferRecordedChannel(receipt, def); inferred != "" {
			if switched, err := def.WithChannel(inferred); err == nil {
				return switched, true
			}
		}
		return types.CrossPlatformApp{}, false
	}
	return def, true
}

func appConfigMatchesReceipt(cfg types.AppConfig, receipt inventory.Receipt) bool {
	if recCh := strings.TrimSpace(receipt.Channel); recCh != "" {
		cfgCh := strings.TrimSpace(cfg.Channel)
		if cfgCh == "" {
			cfgCh = strings.TrimSpace(cfg.InstallMethod)
		}
		return strings.EqualFold(cfgCh, recCh)
	}
	if recMgr := strings.TrimSpace(receipt.Manager); recMgr != "" && recMgr != "unknown" {
		return strings.EqualFold(strings.TrimSpace(cfg.InstallMethod), recMgr)
	}
	return true
}

// switchUninstallOldChannel removes the previous channel during a channel
// switch; tests may override getUninstallInstaller to intercept package-manager calls.
func switchUninstallOldChannel(ctx context.Context, out io.Writer, oldCfg types.AppConfig, repo types.Repository) error {
	ctx = installers.WithItemScope(ctx, oldCfg.InstallScope)
	var installer types.BaseInstaller
	if !providers.Policy(oldCfg.InstallMethod).ScriptDownload {
		installer = getUninstallInstaller(ctx, oldCfg.InstallMethod)
		if installer == nil {
			return fmt.Errorf("no uninstall handler is available for install method %q", oldCfg.InstallMethod)
		}
	}
	if _, err := uninstallConfiguredApplication(ctx, oldCfg, installer, repo, false); err != nil {
		return err
	}
	// The new channel's hooks add back what it needs. Its config_files stay on
	// record, so the user's originals can still be restored later.
	if err := removeShellActions(ctx, repo, config.CrossPlatformSettings{}, oldCfg, nil, false, out); err != nil {
		fmt.Fprintf(out, "Warning: the shell startup lines of the old channel were not removed: %v\n", err)
	}
	return clearUninstallRecords(repo, oldCfg.Name)
}

// prepareChannelSwitches checks apps for channel switches against repo. When
// any app is switching from a different recorded channel, every switch is first
// validated (failing before any change if an old channel cannot uninstall),
// then each old channel is uninstalled and its records cleared so the new
// channel can install cleanly.
func prepareChannelSwitches(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository) error {
	if repo == nil {
		return nil
	}
	var plans []channelSwitchPlan
	for _, app := range apps {
		if plan, switching := detectChannelSwitch(repo, app); switching {
			plans = append(plans, plan)
		}
	}
	if len(plans) == 0 {
		return nil
	}

	// Validate all switches before removing anything.
	for _, plan := range plans {
		if !plan.CanRemove {
			return fmt.Errorf("cannot switch %s from channel %q to %q: %s; run 'devex uninstall --app %q' first",
				plan.App.Name, plan.OldChannel, plan.NewChannel, plan.Reason, plan.App.Name)
		}
		if !providers.Policy(plan.OldConfig.InstallMethod).ScriptDownload && getUninstallInstaller(ctx, plan.OldConfig.InstallMethod) == nil {
			return fmt.Errorf("cannot switch %s from channel %q to %q: no uninstall support for %q; run 'devex uninstall --app %q' first",
				plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldConfig.InstallMethod, plan.App.Name)
		}
	}

	if out == nil {
		out = io.Discard
	}
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Fprintf(out, "Switching %s from channel %s to %s: uninstalling %s channel first...\n",
			plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldChannel)
		if err := switchUninstallOldChannel(ctx, out, plan.OldConfig, repo); err != nil {
			return fmt.Errorf("cannot switch %s from channel %q to %q: uninstalling %s channel failed: %w; run 'devex uninstall --app %q' first",
				plan.App.Name, plan.OldChannel, plan.NewChannel, plan.OldChannel, err, plan.App.Name)
		}
	}
	return nil
}
