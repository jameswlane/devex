package installers

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// ScriptMethod identifies the built-in method whose command runs in the CLI shell.
func ScriptMethod(method string) bool {
	return config.IsBuiltinInstallMethod(method) && method != types.InstallMethodPlugin
}

func checkChannelCommands(settings config.CrossPlatformSettings, app types.AppConfig) error {
	if !providers.Policy(app.InstallMethod).Known {
		return providers.MissingPolicyError(app.InstallMethod)
	}
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return err
	}
	policy := utils.InstallHookPolicy{Validator: validator, AppName: app.Name}
	command := app.InstallCommand
	hooks := slices.Concat(app.PreInstall, app.PostInstall)
	if ScriptMethod(app.InstallMethod) {
		command, err = ScriptInstallCommand(app)
		if err != nil {
			return err
		}
		hooks = append(hooks, types.InstallCommand{Shell: command})
	}
	if err := types.CheckInstallCommandSyntax(app.InstallMethod, command); err != nil {
		return err
	}
	for _, hook := range hooks {
		if hook.Shell != "" {
			_, err = policy.Check(hook)
		} else {
			_, err = utils.InstallHookPrivilege(hook)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckChannelInstall checks the selected option without starting its lifecycle.
// A preview can use a cached plugin, but never bootstraps a missing one.
func CheckChannelInstall(ctx context.Context, app types.CrossPlatformApp, oldPackages []string, settings config.CrossPlatformSettings, preview bool, plugins *bootstrap.PreviewPlugins) error {
	if err := app.Validate(); err != nil {
		return err
	}
	cfg := app.ToLegacyAppConfig()
	if err := checkChannelCommands(settings, cfg); err != nil {
		return err
	}
	policy, err := security.LoadOrgPolicy(settings.HomeDir)
	if err != nil {
		return err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return err
	}
	// The old channel can still own these packages and hold the ports.
	// The install checks the original requirements again after removal.
	requirements := cfg.SystemRequirements
	requirements.RequiredPorts = nil
	requirements.ConflictingPackages = slices.DeleteFunc(slices.Clone(requirements.ConflictingPackages), func(pkg string) bool {
		return slices.Contains(oldPackages, pkg)
	})
	if err := system.CheckApplicationRequirements(ctx, app.Name, requirements, func(string) {}); err != nil {
		return err
	}
	if err := checkChannelPolicy(ctx, policy, app, cfg, preview, plugins); err != nil {
		return err
	}
	if err := CheckAppHookTerminal(ctx, cfg); err != nil {
		return err
	}
	if ScriptMethod(cfg.InstallMethod) || cfg.IsHookDrivenCurlpipe() {
		return nil
	}
	if preview && plugins == nil {
		return bootstrap.ErrPluginNotInstalled
	}
	return checkPluginInstall(ctx, app, policy, plugins)
}

func checkChannelPolicy(ctx context.Context, policy *security.OrgPolicy, app types.CrossPlatformApp, cfg types.AppConfig, preview bool, plugins *bootstrap.PreviewPlugins) error {
	name := types.InstallPluginName(cfg.InstallMethod, cfg.InstallCommand)
	if err := policy.CheckPlugin(name); err != nil {
		return err
	}
	if !preview {
		if err := PrepareAppPlugin(ctx, cfg); err != nil {
			return err
		}
	}
	// Source rules need the schema of the plugin prepared above.
	if err := policy.CheckApp(ctx, app); err != nil {
		if preview && errors.Is(err, pluginschema.ErrUnavailable) && !plugins.HasInstalled(name) {
			return bootstrap.ErrPluginNotInstalled
		}
		return err
	}
	return nil
}

// Validate before setting DryRun so a real switch can update an older plugin
// for a new item field. The plugin itself only receives a dry run.
func validateChannelRequest(ctx context.Context, opt types.InstallOption, name string, req sdk.Request, plugins *bootstrap.PreviewPlugins) error {
	if plugins != nil {
		if !opt.IsVisualStudio() {
			return nil
		}
		// An older plugin would accept the request and drop the workloads.
		return CheckVisualStudio(ctx, plugins.Source(name), req, true)
	}
	if testMode || providerRequestRunnerForTesting != nil || !UsesStructuredProviderItem(ctx, opt.Provider, opt.Config) {
		return nil
	}
	_, _, failed, err := ValidateProviderRequest(ctx, pluginBootstrap, name, req)
	if err != nil {
		return err
	}
	for i := range req.Items {
		if result, rejected := failed[i]; rejected {
			return errors.New(result.Error)
		}
	}
	return nil
}

func checkPluginInstall(ctx context.Context, app types.CrossPlatformApp, policy *security.OrgPolicy, preview *bootstrap.PreviewPlugins) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	opt := app.SelectedOption()
	metadata := func(name, version string) (sdk.PluginMetadata, error) {
		return pluginBootstrap.EnsurePluginVersionWithContext(ctx, name, version)
	}
	run := pluginBootstrap.RunInstalledPlugin
	describe := pluginBootstrap.DescribePlugin
	if preview != nil {
		metadata, run, describe = preview.Metadata, preview.DryRun, preview.Describe
	} else if testMode || providerRequestRunnerForTesting != nil {
		metadata = func(string, string) (sdk.PluginMetadata, error) {
			info, _ := ProviderPluginInfo(ctx, opt.Provider)
			return sdk.PluginMetadata{PluginInfo: info}, nil
		}
		run = func(ctx context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
			return RunProviderRequest(ctx, opt.Provider, req)
		}
		describe = nil
	}
	name, req, err := InstallRequest(app, metadata)
	if err != nil {
		return err
	}
	if name == "" {
		return errors.New("no install request for this channel")
	}
	opts := sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}}
	if len(opt.Hooks.PreInstall) > 0 {
		opts.Env = []string{"DEVEX_PRE_INSTALL_HOOKS=1"}
	}
	if err := validateChannelRequest(ctx, opt, name, req, preview); err != nil {
		return err
	}
	req.Options.DryRun = true
	req.Options.NoCache = viper.GetBool("no-cache")
	req.Options.Offline = viper.GetBool("offline")
	resp, err := run(ctx, name, req, opts)
	if failure := resp.Err(); failure != nil {
		return failure
	}
	if err != nil {
		return err
	}
	if describe == nil {
		return ctx.Err()
	}
	if preview == nil {
		// The install refuses the same downloads, but only after the old version is gone.
		if err := policy.CheckRequestDownloads(ctx, pluginBootstrap.Schemas(), name, req, opts); err != nil {
			return err
		}
	}
	desc, err := describe(ctx, name, req)
	if err != nil {
		// Describe is optional, and the dry run already accepted the request.
		return ctx.Err()
	}
	if err := policy.CheckDescription(desc); err != nil {
		return err
	}
	if req.Options.Offline {
		return nil
	}
	return checkChannelDownloads(ctx, opt.Config, desc.Downloads)
}
