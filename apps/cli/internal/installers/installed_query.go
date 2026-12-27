package installers

import (
	"context"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type installedPluginQueryExecutor interface {
	installedPluginSource
	pluginInstalledExecutor
}

// InstalledOnHost asks the provider plugin for app.SelectedOption() whether
// app is currently installed on the host. It queries only an already installed
// plugin that advertises is-installed and never downloads, updates, or
// schema-checks plugins.
func InstalledOnHost(ctx context.Context, app types.CrossPlatformApp) (installed, known bool) {
	opt := app.SelectedOption()
	provider := strings.TrimSpace(opt.Provider)
	if provider == "" || config.IsBuiltinInstallMethod(provider) || len(opt.Config) == 0 {
		return false, false
	}
	req, err := BuildProviderRequest(sdk.CommandIsInstalled, []types.CrossPlatformApp{app})
	if err != nil {
		return false, false
	}
	queryCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()

	if providerRequestRunnerForTesting != nil {
		resp, runErr := providerRequestRunnerForTesting(queryCtx, provider, req)
		return installedStatusFromResponse(app.Name, resp, runErr)
	}
	if testMode {
		return false, false
	}
	var exec installedPluginQueryExecutor = pluginBootstrap
	if pluginBootstrap == nil {
		readOnly, bootErr := bootstrap.NewPluginBootstrap(true)
		if bootErr != nil {
			return false, false
		}
		exec = readOnly
	}
	return installedOnHostWithExecutor(queryCtx, exec, app.Name, provider, opt.Config, req)
}

func installedOnHostWithExecutor(ctx context.Context, exec installedPluginQueryExecutor, appName, provider string, providerConfig map[string]any, req sdk.Request) (installed, known bool) {
	pluginName := providers.PluginPrefix + provider
	meta, ok := exec.InstalledPlugins(ctx)[pluginName]
	if !ok || !meta.HasCommand(sdk.CommandIsInstalled) {
		return false, false
	}
	if binary, _ := providerConfig["installed_binary"].(string); slices.Contains(meta.Capabilities, sdk.CapabilityRequiresInstalledBinary) && strings.TrimSpace(binary) == "" {
		return false, false
	}
	resp, runErr := runInstalledPlugin(ctx, exec, pluginName, req, quietPluginIO())
	return installedStatusFromResponse(appName, resp, runErr)
}

func installedStatusFromResponse(appName string, resp sdk.Response, runErr error) (installed, known bool) {
	res, ok := resp.ResultFor(appName)
	if !ok {
		return false, false
	}
	switch res.Status {
	case sdk.StatusInstalled, sdk.StatusAlreadyInstalled:
		if runErr != nil {
			return false, false
		}
		return true, true
	case sdk.StatusNotInstalled:
		return false, true
	default:
		return false, false
	}
}
