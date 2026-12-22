package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type packageMaintenanceExecutor interface {
	EnsureMaintenancePlugin(context.Context, string) (sdk.PluginMetadata, error)
	RunPluginWithIO(context.Context, string, sdk.Request, sdk.OperationIO) (sdk.Response, error)
}

type packageMaintenanceOperation struct {
	manager  string
	command  string
	packages []string
	scope    string
	args     []string
	// items carries provider-owned catalog items (opt.Config) for providers
	// whose plugins take structured items; the plugin resolves what to upgrade.
	items []json.RawMessage
}

// NewUpdateCmd refreshes repository metadata without upgrading applications.
func NewUpdateCmd(settings config.CrossPlatformSettings) *cobra.Command {
	return newPackageMaintenanceCmdWithRepo("update", nil, settings, nil)
}

// NewUpgradeCmd upgrades only packages belonging to the selected applications.
func NewUpgradeCmd(settings config.CrossPlatformSettings) *cobra.Command {
	return newPackageMaintenanceCmdWithRepo("upgrade", nil, settings, nil)
}

// maintenancePluginSchemas builds the checker update and upgrade validate
// plugin-owned configuration with; specs replace it with a stub.
var maintenancePluginSchemas = pluginSchemaChecker

var maintenanceExecutor = func(ctx context.Context, provider pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
	if provider != nil {
		if pb := provider(); pb != nil {
			return pb, nil
		}
	}
	pb, err := bootstrap.NewPluginBootstrap(viper.GetBool("offline") || viper.GetBool("skip-plugin-download"))
	if err != nil {
		return nil, err
	}
	if err := pb.Initialize(ctx); err != nil {
		return nil, err
	}
	return pb, nil
}

func newPackageMaintenanceCmd(action string, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) *cobra.Command {
	return newPackageMaintenanceCmdWithRepo(action, nil, settings, provider)
}

func newPackageMaintenanceCmdWithRepo(action string, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) *cobra.Command {
	cmd := &cobra.Command{
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		Use:         action + " [apps...]", Short: "Refresh package metadata for configured applications",
		Long:    "Refresh repository metadata once per selected package manager. No packages are upgraded. With no selection, use configured applications (or catalog defaults).",
		Example: "  devex " + action + " git\n  devex " + action + " --categories development --dry-run\n  devex " + action + " --non-interactive",
		Args:    cobra.ArbitraryArgs, SilenceUsage: true,
	}
	if action == "upgrade" {
		cmd.Short = "Upgrade packages for configured applications"
		cmd.Long = "Upgrade only packages belonging to selected applications. With no selection, use configured applications (or catalog defaults). Managers without safe selected-package upgrades fail explicitly; no system-wide upgrade is substituted."
	}
	cmd.Flags().Bool("non-interactive", false, "Run without interactive prompts")
	cmd.Flags().StringSlice("categories", nil, "Select applications by category")
	cmd.Flags().Bool("dry-run", false, "Show exact plugin arguments without running the maintenance operation")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Bind the executing command, avoiding sibling flags sharing a Viper key.
		if err := viper.BindPFlags(cmd.Flags()); err != nil {
			return err
		}
		// Plugin settings and catalog provider sections reach the plugins
		// below, so they pass the same schema gate as install before
		// anything is planned, dry runs included.
		settings.PluginSchemas = maintenancePluginSchemas(settings.HomeDir, provider)
		if err := config.RequirePluginConfig(cmd.Context(), settings.PluginSchemas, settings); err != nil {
			return err
		}
		// Select first, then resolve each app once: an installed app follows
		// its installed definition, any other app the channel preferences.
		// A per-app failure does not stop maintenance for the others.
		apps, _, err := agentapi.SelectRequestedApplications(cmd.Context(), settings, agentapi.PlanRequest{
			Names:        args,
			Categories:   viper.GetStringSlice("categories"),
			SkipChannels: true,
		})
		if err != nil {
			return err
		}
		prefs := channels.PreferencesFromViper()
		// Upgrade can move an app to a new download URL, so it answers to the
		// same organization policy as install.
		policy, err := security.LoadOrgPolicy(settings.HomeDir)
		if err != nil {
			return err
		}
		var unresolved []error
		resolvedApps := make([]types.CrossPlatformApp, 0, len(apps))
		for _, app := range apps {
			var resolved types.CrossPlatformApp
			var resolveErr error
			if repo != nil && channels.InstalledChannelForApp(repo, app) != "" {
				resolved, resolveErr = channels.InstalledDefinition(repo, app)
				if resolveErr == nil {
					resolved = currentDownloadPin(app, resolved)
				}
			} else {
				resolved, _, resolveErr = channels.Resolve(app, prefs, "")
			}
			if resolveErr != nil {
				unresolved = append(unresolved, resolveErr)
				continue
			}
			if policyErr := policy.CheckApp(cmd.Context(), resolved); policyErr != nil {
				unresolved = append(unresolved, fmt.Errorf("%s: %w", app.Name, policyErr))
				continue
			}
			resolvedApps = append(resolvedApps, resolved)
		}
		apps = resolvedApps
		plan, skipped, failures := planPackageMaintenance(action, apps)
		failures = append(unresolved, failures...)
		for _, name := range skipped {
			cmd.Printf("%s manages its own updates; skipped\n", name)
		}
		for _, failure := range failures {
			cmd.PrintErrln(failure)
		}
		for _, op := range plan {
			cmd.Println("Plugin invocation: " + maintenanceInvocation(op))
		}
		if viper.GetBool("dry-run") {
			return maintenanceFailures(action, failures)
		}
		if len(plan) == 0 {
			return maintenanceFailures(action, failures)
		}
		executor, err := maintenanceExecutor(cmd.Context(), provider)
		if err != nil {
			return errors.Join(maintenanceFailures(action, failures), err)
		}
		ctx := cmd.Context()
		if !interaction.IsInteractiveMode() {
			ctx = sdk.WithUnattended(ctx)
		}
		for _, op := range plan {
			if err := ctx.Err(); err != nil {
				failures = append(failures, err)
				break
			}
			req, reqErr := checkedMaintenanceRequest(ctx, executor, op)
			if reqErr != nil {
				failure := fmt.Errorf("%s %s: %w", op.manager, action, reqErr)
				cmd.PrintErrln(failure)
				failures = append(failures, failure)
				continue
			}
			if _, err := executor.RunPluginWithIO(ctx, "package-manager-"+op.manager, req, sdk.OperationIO{Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()}); err != nil {
				failure := fmt.Errorf("%s %s: %w", op.manager, action, err)
				cmd.PrintErrln(failure)
				failures = append(failures, failure)
			} else {
				cmd.Printf("%s %s succeeded\n", op.manager, action)
			}
		}
		return maintenanceFailures(action, failures)
	}
	return cmd
}

// currentDownloadPin returns the catalog's current entry for an installed
// download-provider channel (curlpipe, deb, appimage), so a changed url or
// checksum reaches the plugin, which reinstalls when the pin differs from
// what it recorded. Other providers, and channels the catalog no longer
// offers, keep the installed definition.
func currentDownloadPin(catalog, installed types.CrossPlatformApp) types.CrossPlatformApp {
	if !providers.Policy(installed.SelectedOption().Provider).RefreshPin {
		return installed
	}
	current, err := catalog.WithChannel(installed.SelectedChannel())
	if err != nil || current.SelectedOption().Provider != installed.SelectedOption().Provider {
		return installed
	}
	return current
}

func maintenanceInvocation(op packageMaintenanceOperation) string {
	parts := make([]string, 0, 1+len(op.args))
	parts = append(parts, "devex-plugin-package-manager-"+op.manager)
	for _, arg := range op.args {
		parts = append(parts, strconv.Quote(arg))
	}
	return strings.Join(parts, " ")
}

func maintenanceFailures(action string, failures []error) error {
	if len(failures) == 0 {
		return nil
	}
	return fmt.Errorf("%s failed (%d failures): %w", action, len(failures), errors.Join(failures...))
}

type maintenanceGroupKey struct {
	manager    string
	scope      string
	structured bool
}

func planPackageMaintenance(action string, apps []types.CrossPlatformApp) ([]packageMaintenanceOperation, []string, []error) {
	grouped := map[maintenanceGroupKey][]string{}
	structured := map[maintenanceGroupKey][]json.RawMessage{}
	var skipped []string
	var failures []error
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.SelfUpdating {
			skipped = append(skipped, app.Name)
			continue
		}
		provider, found := providers.Lookup(opt.Provider)
		if !found || !provider.CatalogKnown {
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, providers.MissingPolicyError(opt.Provider)))
			continue
		}
		policy := provider.Catalog
		supported := slices.Contains(policy.Maintenance, action)
		if !supported {
			failures = append(failures, fmt.Errorf("%s: manager %q does not support safe %s through this CLI", app.Name, opt.Provider, action))
			continue
		}
		if action == "update" {
			grouped[maintenanceGroupKey{manager: opt.Provider}] = nil
			continue
		}
		if opt.IsHookDrivenCurlpipe() {
			failures = append(failures, fmt.Errorf("%s: install hooks have no upgrade step; reinstall it with devex install", app.Name))
			continue
		}
		if policy.UpgradeItem && types.HasStructuredProviderFields(opt.Config) {
			raw, err := installers.BuildProviderItem(app.Name, opt.Config)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
				continue
			}
			// Download providers decide from the artifact pin whether the
			// catalog entry changed and reinstall only then.
			key := maintenanceGroupKey{manager: opt.Provider, structured: true}
			if opt.Scope == "user" {
				key.scope = "--scope=user"
			}
			grouped[key] = append(grouped[key], app.Name)
			structured[key] = append(structured[key], raw)
			continue
		}
		if policy.RefreshPin {
			failures = append(failures, fmt.Errorf("%s: the %s option has no url to upgrade from", app.Name, opt.Provider))
			continue
		}
		packages, scope, err := maintenancePackages(opt)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
			continue
		}
		if len(packages) == 0 {
			failures = append(failures, fmt.Errorf("%s: no package identifiers configured", app.Name))
			continue
		}
		valid := true
		for _, pkg := range packages {
			if strings.HasPrefix(pkg, "-") || strings.ContainsAny(pkg, "\"'\\") {
				valid = false
			}
		}
		if !valid {
			failures = append(failures, fmt.Errorf("%s: unsafe package identifier", app.Name))
			continue
		}
		key := maintenanceGroupKey{manager: opt.Provider, scope: scope}
		grouped[key] = append(grouped[key], packages...)
	}
	keys := make([]maintenanceGroupKey, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].manager != keys[j].manager {
			return keys[i].manager < keys[j].manager
		}
		if keys[i].scope != keys[j].scope {
			return keys[i].scope < keys[j].scope
		}
		return !keys[i].structured && keys[j].structured
	})
	plan := make([]packageMaintenanceOperation, 0, len(keys))
	for _, key := range keys {
		command := action
		args := []string{command}
		scope := ""
		if key.scope != "" {
			args = append(args, key.scope)
			_, scope, _ = strings.Cut(key.scope, "=")
		}
		var pkgs []string
		seen := map[string]bool{}
		for _, pkg := range grouped[key] {
			if !seen[pkg] {
				args = append(args, pkg)
				pkgs = append(pkgs, pkg)
				seen[pkg] = true
			}
		}
		plan = append(plan, packageMaintenanceOperation{
			manager:  key.manager,
			command:  command,
			packages: pkgs,
			scope:    scope,
			args:     args,
			items:    structured[key],
		})
	}
	return plan, skipped, failures
}

// Registry metadata supports planning. The executable must independently
// confirm that the operation is safe for the requested scope.
func checkedMaintenanceRequest(ctx context.Context, executor packageMaintenanceExecutor, op packageMaintenanceOperation) (sdk.Request, error) {
	name := providers.PluginPrefix + op.manager
	meta, err := executor.EnsureMaintenancePlugin(ctx, name)
	if err != nil {
		return sdk.Request{}, fmt.Errorf("plugin_unavailable: %s: %w", name, err)
	}
	if err := sdk.CheckAPIVersion(name, meta.APIVersion); err != nil {
		return sdk.Request{}, err
	}
	if meta.Catalog == nil {
		return sdk.Request{}, providers.MissingPolicyError(op.manager)
	}
	if meta.Name != name || !meta.HasCommand(op.command) || !slices.Contains(meta.Catalog.Maintenance, op.command) {
		return sdk.Request{}, fmt.Errorf("%s does not declare safe %s", name, op.command)
	}
	return maintenanceRequest(op)
}

func maintenanceRequest(op packageMaintenanceOperation) (sdk.Request, error) {
	req := sdk.NewRequest(op.command)
	if op.scope != "" {
		req.Options.Scope = op.scope
	}
	var optMap map[string]any
	if op.scope != "" {
		optMap = map[string]any{"scope": op.scope}
	}
	if len(op.items) > 0 {
		req.Items = append(req.Items, op.items...)
		return req, nil
	}
	for _, pkg := range op.packages {
		raw, err := sdk.MarshalItem(sdk.PackagesItem{
			ID:       pkg,
			Packages: []string{pkg},
			Options:  optMap,
		})
		if err != nil {
			return sdk.Request{}, err
		}
		req.Items = append(req.Items, raw)
	}
	return req, nil
}

// maintenancePackages keeps the declared scope and omits install-only
// options. A kind selection cannot be expressed by a package name alone.
func maintenancePackages(opt types.InstallOption) ([]string, string, error) {
	request, err := opt.ResolvePackages()
	if err != nil {
		return nil, "", err
	}
	policy := providers.Policy(opt.Provider)
	var scope string
	for _, flag := range request.Options {
		key, value, _ := strings.Cut(flag, "=")
		if key == policy.Selector {
			// A kind-specific upgrade cannot safely fall back to a package upgrade.
			return nil, "", fmt.Errorf("unsafe package identifier: cannot upgrade with %s", key)
		}
		if key != policy.ScopeOption {
			continue
		}
		if scope != "" && scope != flag {
			_, previous, _ := strings.Cut(scope, "=")
			return nil, "", fmt.Errorf("conflicting %s values %q and %q", key, previous, value)
		}
		scope = flag
	}
	return request.Packages, scope, nil
}
