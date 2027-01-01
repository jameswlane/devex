package installers

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	systemAccessEnsureTimeout   = 30 * time.Second
	systemAccessDescribeTimeout = 10 * time.Second
)

type pluginSystemAccessDescriber interface {
	EnsurePluginVersionWithContext(ctx context.Context, pluginName, minVersion string) (sdk.PluginMetadata, error)
	DescribePlugin(ctx context.Context, pluginName string, req sdk.Request) (sdk.Description, error)
}

// NeedsSystemAccess asks the app's plugin to describe the install request the
// TUI will send and reports whether any planned action requires system scope.
func NeedsSystemAccess(ctx context.Context, app types.CrossPlatformApp) (bool, error) {
	if pluginBootstrap == nil {
		return false, nil
	}
	return needsSystemAccess(ctx, pluginBootstrap, app)
}

func needsSystemAccess(ctx context.Context, plugins pluginSystemAccessDescriber, app types.CrossPlatformApp) (bool, error) {
	if app.SelectedOption().Provider == "docker" {
		return false, nil
	}
	pluginName, req, err := InstallRequest(app, func(pluginName, minVersion string) (sdk.PluginMetadata, error) {
		return ensurePluginForDescribe(ctx, plugins, pluginName, minVersion)
	})
	if err != nil || pluginName == "" {
		return false, err
	}

	describeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
	if app.SelectedOption().IsVisualStudio() {
		if err := CheckVisualStudio(describeCtx, plugins, req, false); err != nil {
			return false, err
		}
	}
	desc, err := plugins.DescribePlugin(describeCtx, pluginName, req)
	if err != nil {
		if errors.Is(err, sdk.ErrDescribeUnsupported) {
			return false, nil
		}
		return false, err
	}
	for _, action := range desc.Actions {
		if action.Scope == sdk.ScopeSystem {
			return true, nil
		}
	}
	return false, nil
}

// InstallRequest builds the request that installing app sends, and names the
// plugin it goes to. The name is empty when no plugin installs the app: DevEx
// runs its script or hooks itself. metadata returns an installed plugin, which
// decides the shape of the request.
func InstallRequest(app types.CrossPlatformApp, metadata func(pluginName, minVersion string) (sdk.PluginMetadata, error)) (string, sdk.Request, error) {
	opt := app.SelectedOption()
	if opt.Provider == "" || types.InstallsWithoutPlugin(opt.Provider) || opt.IsHookDrivenCurlpipe() || !providers.Policy(opt.Provider).Known {
		return "", sdk.Request{}, nil
	}
	if opt.Provider == types.InstallMethodPlugin {
		pluginName, minVersion, req, err := BuildPluginCommandRequest(opt.InstallCommand())
		if err != nil {
			return "", sdk.Request{}, err
		}
		_, err = metadata(pluginName, minVersion)
		return pluginName, req, err
	}
	pluginName := providers.PluginPrefix + opt.Provider
	// Structured dispatch depends on the installed plugin's metadata.
	meta, err := metadata(pluginName, "")
	if err != nil {
		return "", sdk.Request{}, err
	}
	if opt.UsesStructuredItem(func(string) bool { return slices.Contains(meta.Schemas, "item") }) {
		req, err := BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
		req.Options.Scope = opt.Scope
		return pluginName, req, err
	}
	command := ""
	packages := opt.Packages()
	if len(packages) == 0 {
		command = opt.InstallCommand()
	}
	req, err := PackageInstallRequest(opt.Provider, command, packages, opt.Flags())
	if opt.Scope != "" && req.Options.Scope == "" {
		req.Options.Scope = opt.Scope
	}
	return pluginName, req, err
}

func ensurePluginForDescribe(ctx context.Context, plugins pluginSystemAccessDescriber, pluginName, minVersion string) (sdk.PluginMetadata, error) {
	ensureCtx, cancel := context.WithTimeout(ctx, systemAccessEnsureTimeout)
	defer cancel()
	return plugins.EnsurePluginVersionWithContext(ensureCtx, pluginName, minVersion)
}
