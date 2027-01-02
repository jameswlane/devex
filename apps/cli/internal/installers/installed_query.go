package installers

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const wingetPluginName = providers.PluginPrefix + "winget"

// RunInstalledQuery retries only winget's transient HRESULT. The caller owns
// the deadline for the entire query, including the backoff between attempts.
func RunInstalledQuery(ctx context.Context, plugin string, run func() (sdk.Response, error)) (sdk.Response, error) {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return sdk.Response{}, err
		}
		resp, err := run()
		if err == nil || plugin != wingetPluginName || attempt >= 3 || !strings.Contains(strings.ToLower(err.Error()), "0x8a150001") {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return sdk.Response{}, ctx.Err()
		case <-time.After(time.Duration(attempt) * 150 * time.Millisecond):
		}
	}
}

// WingetCheckWarning gives every caller the same key for a failed check.
// A missing plugin affects the entire plan, so it has no application name.
func WingetCheckWarning(name string, err error) (key, message string) {
	if strings.Contains(err.Error(), "plugin "+wingetPluginName+" is not installed") {
		return wingetPluginName + ":", "Warning: DevEx couldn't check which winget applications are already installed because its winget plugin isn't installed yet."
	}
	return wingetPluginName + ":" + name, fmt.Sprintf("Warning: DevEx couldn't check %s with winget: %v. It may already be installed.", name, err)
}

func queryInstalledStatus(ctx context.Context, appName, plugin string, query func() (sdk.Response, error)) (bool, bool) {
	resp, err := RunInstalledQuery(ctx, plugin, query)
	installed, known := installedStatusFromResponse(appName, resp, err)
	if !known && plugin == wingetPluginName && err != nil && ctx.Err() != context.Canceled {
		key, msg := WingetCheckWarning(appName, err)
		WarnUnansweredPluginOnce(os.Stderr, key, msg)
	}
	return installed, known
}

type installedPluginQueryExecutor interface {
	installedPluginSource
	pluginInstalledExecutor
}

// InstalledOnHost asks the provider plugin for app.SelectedOption() whether
// app is currently installed on the host. It queries only an already installed
// plugin that advertises is-installed. Visual Studio also needs a compatible schema.
func InstalledOnHost(ctx context.Context, app types.CrossPlatformApp) (installed, known bool) {
	opt := app.SelectedOption()
	provider := strings.TrimSpace(opt.Provider)
	if provider == "" || config.IsBuiltinInstallMethod(provider) || len(opt.Config) == 0 {
		return false, false
	}
	req := sdk.NewRequest(sdk.CommandIsInstalled)
	// Native scope flags select the copy. Keep the app ID for ResultFor.
	if !opt.IsVisualStudio() && len(opt.Flags()) > 0 && providers.Policy(provider).ScopeOption != "" {
		packages, err := opt.ResolvePackages()
		if err != nil {
			return false, false
		}
		options, _, scope := sdk.ParseFlagArgs(packageSelectors(provider, packages.Options))
		req.Options.Scope = scope
		opt.Config = types.ProviderConfig(packages.Packages, options)
	}
	if req.Options.Scope == "" {
		req.Options.Scope = opt.Scope
	}
	raw, err := BuildProviderItem(app.Name, opt.Config)
	if err != nil {
		return false, false
	}
	req.Items = append(req.Items, raw)
	queryCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()

	if providerRequestRunnerForTesting != nil {
		return queryInstalledStatus(queryCtx, app.Name, providers.PluginPrefix+provider, func() (sdk.Response, error) {
			return providerRequestRunnerForTesting(queryCtx, provider, req)
		})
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
	return queryInstalledStatus(ctx, appName, pluginName, func() (sdk.Response, error) {
		if (types.InstallOption{Provider: provider, Config: providerConfig}).IsVisualStudio() {
			if err := CheckVisualStudio(ctx, exec, req, true); err != nil {
				return sdk.Response{}, err
			}
		}
		resp, err := runInstalledPlugin(ctx, exec, pluginName, req, quietPluginIO())
		if err == nil && notesRestarts(pluginName) {
			NoteStudioCheck(appName, resp)
		}
		return resp, err
	})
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
