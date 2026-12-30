package installers

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// WingetPreviewInfo supplies the documented scope defaults when the plugin
// is not yet installed. Live metadata always takes precedence.
func WingetPreviewInfo() sdk.PluginInfo {
	return sdk.PluginInfo{Commands: []sdk.PluginCommand{{
		Name:      sdk.CommandInstall,
		Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		ScopePrivileges: map[string]*sdk.OperationPrivilege{
			"user":    {Scope: sdk.ScopeUser},
			"machine": {Scope: sdk.ScopeSystem},
			"system":  {Scope: sdk.ScopeSystem},
		},
	}}}
}

// PackagePrivilege resolves the same command for planning and execution.
func PackagePrivilege(info sdk.PluginInfo, provider, command, scope string) *sdk.OperationPrivilege {
	req := sdk.NewRequest(sdk.CommandInstall)
	if provider == types.InstallMethodPlugin {
		_, _, parsed, err := BuildPluginCommandRequest(command)
		if err != nil {
			return nil
		}
		req = parsed
	} else {
		req.Options.Scope = scope
	}
	return sdk.PluginOperationPrivilege(info, req)
}

// CheckAppHookTerminal checks both stages before any hook or package runs,
// including for callers without a terminal plan. Never download for a preview.
func CheckAppHookTerminal(ctx context.Context, app types.AppConfig) error {
	hooks := types.Hooks{PreInstall: app.PreInstall, PostInstall: app.PostInstall}
	if types.CatalogOS() != "windows" || hooks.IsEmpty() {
		return nil
	}
	var pkg sdk.OperationScope
	if !app.IsHookDrivenCurlpipe() {
		name := types.InstallPluginName(app.InstallMethod, app.InstallCommand)
		meta := pluginBootstrap.InstalledPlugins(ctx)[name]
		if app.InstallMethod == "winget" && !meta.HasCommand(sdk.CommandInstall) {
			meta.PluginInfo = WingetPreviewInfo()
		}
		flags := app.Options
		if resolved, err := types.ResolvePackageInstall(app.InstallMethod, app.InstallCommand, app.Packages, flags); err == nil {
			flags = resolved.Options
		}
		_, _, scope := sdk.ParseFlagArgs(flags)
		if scope == "" {
			scope = app.InstallScope
		}
		if priv := PackagePrivilege(meta.PluginInfo, app.InstallMethod, app.InstallCommand, scope); priv != nil {
			pkg = priv.Scope
		}
	}
	hook, err := utils.WindowsHookScope(hooks, pkg)
	if err != nil {
		return err
	}
	return utils.WindowsHookTerminal(hook, sdk.NewPrivilegeResolver().Elevated)
}
