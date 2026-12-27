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
	opt := app.SelectedOption()
	if opt.Provider == "" || opt.Provider == "script" || opt.Provider == "docker" || opt.IsHookDrivenCurlpipe() {
		return false, nil
	}
	if !providers.Policy(opt.Provider).Known {
		return false, nil
	}

	var (
		pluginName string
		req        sdk.Request
		err        error
	)
	if opt.Provider == types.InstallMethodPlugin {
		var minVersion string
		pluginName, minVersion, req, err = BuildPluginCommandRequest(opt.InstallCommand())
		if err != nil {
			return false, err
		}
		if _, err = ensurePluginForDescribe(ctx, plugins, pluginName, minVersion); err != nil {
			return false, err
		}
	} else {
		pluginName = providers.PluginPrefix + opt.Provider
		// Structured dispatch depends on the installed plugin's metadata.
		meta, ensureErr := ensurePluginForDescribe(ctx, plugins, pluginName, "")
		if ensureErr != nil {
			return false, ensureErr
		}
		if opt.UsesStructuredItem(func(string) bool { return slices.Contains(meta.Schemas, "item") }) {
			req, err = BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
			if err != nil {
				return false, err
			}
			req.Options.Scope = opt.Scope
		} else {
			command := ""
			packages := opt.Packages()
			if len(packages) == 0 {
				command = opt.InstallCommand()
			}
			req, err = PackageInstallRequest(opt.Provider, command, packages, opt.Flags())
			if err != nil {
				return false, err
			}
			if opt.Scope != "" && req.Options.Scope == "" {
				req.Options.Scope = opt.Scope
			}
		}
	}

	describeCtx, cancel := context.WithTimeout(ctx, systemAccessDescribeTimeout)
	defer cancel()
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

func ensurePluginForDescribe(ctx context.Context, plugins pluginSystemAccessDescriber, pluginName, minVersion string) (sdk.PluginMetadata, error) {
	ensureCtx, cancel := context.WithTimeout(ctx, systemAccessEnsureTimeout)
	defer cancel()
	return plugins.EnsurePluginVersionWithContext(ensureCtx, pluginName, minVersion)
}
