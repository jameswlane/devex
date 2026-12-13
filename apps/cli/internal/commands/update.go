package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type packageMaintenanceExecutor interface {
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
	cmd.Flags().Bool("dry-run", false, "Show exact plugin arguments without initializing or executing plugins")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Bind the executing command, avoiding sibling flags sharing a Viper key.
		if err := viper.BindPFlags(cmd.Flags()); err != nil {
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
			for _, native := range maintenanceNativeCommands(op) {
				cmd.Println("Native invocation: " + native)
			}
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
			req, reqErr := maintenanceRequest(op)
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
	switch installed.SelectedOption().Provider {
	case "curlpipe", "deb", "appimage":
	default:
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
	manager string
	scope   string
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
		supported := false
		switch opt.Provider {
		case "apt", "dnf", "zypper", "xbps", "eopkg", "winget":
			supported = true
		case "apk", "emerge":
			supported = action == "update"
		case "snap", "nixpkgs", "mas", "mise", "curlpipe", "deb", "appimage", "npm", "pnpm":
			supported = action == "upgrade"
		}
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
		if opt.Provider != "apt" && types.HasStructuredProviderFields(opt.Config) {
			raw, err := installers.BuildProviderItem(app.Name, opt.Config)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
				continue
			}
			// Download providers decide from the artifact pin whether the
			// catalog entry changed and reinstall only then.
			key := maintenanceGroupKey{manager: opt.Provider}
			if opt.Scope == "user" {
				key.scope = "--user"
			}
			grouped[key] = append(grouped[key], app.Name)
			structured[key] = append(structured[key], raw)
			continue
		}
		if opt.Provider == "curlpipe" || opt.Provider == "deb" || opt.Provider == "appimage" {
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
		return keys[i].scope < keys[j].scope
	})
	plan := make([]packageMaintenanceOperation, 0, len(keys))
	for _, key := range keys {
		command := action
		args := []string{command}
		scope := ""
		if key.scope != "" {
			args = append(args, key.scope)
			if strings.HasPrefix(key.scope, "--scope=") {
				scope = strings.TrimPrefix(key.scope, "--scope=")
			} else if key.scope == "--user" {
				scope = "user"
			}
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

func maintenanceRequest(op packageMaintenanceOperation) (sdk.Request, error) {
	req := sdk.NewRequest(op.command)
	if op.scope != "" {
		req.Options.Scope = op.scope
	}
	var optMap map[string]any
	if op.scope != "" {
		if op.manager == "curlpipe" && op.scope == "user" {
			optMap = map[string]any{"user": true}
		} else {
			optMap = map[string]any{"scope": op.scope}
		}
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

// maintenancePackages resolves identifiers the way installation does, from
// install_command or from packages and options, so an upgrade targets the
// packages that were installed. Zypper keeps its --type selection in packages,
// which the identifier check refuses rather than upgrading a different kind of
// package. Winget returns its --scope separately so user-scope, machine-scope,
// and unscoped upgrades stay grouped by scope and unattended runs keep the
// explicit scope required by the winget plugin.
func maintenancePackages(opt types.InstallOption) ([]string, string, error) {
	request, err := opt.ResolvePackages()
	if err != nil {
		return nil, "", err
	}
	switch opt.Provider {
	case "zypper":
		return append(request.Options, request.Packages...), "", nil
	case "winget":
		scope := ""
		var extra []string
		for _, flag := range request.Options {
			if strings.HasPrefix(flag, "--scope=") {
				if scope != "" && scope != flag {
					return nil, "", fmt.Errorf("conflicting --scope values %q and %q", strings.TrimPrefix(scope, "--scope="), strings.TrimPrefix(flag, "--scope="))
				}
				scope = flag
			} else {
				extra = append(extra, flag)
			}
		}
		return append(extra, request.Packages...), scope, nil
	default:
		return request.Packages, "", nil
	}
}

// maintenanceNativeCommands documents the audited plugin contracts.
func maintenanceNativeCommands(op packageMaintenanceOperation) []string {
	if len(op.items) > 0 {
		// The plugin builds the native command from structured items itself.
		return nil
	}
	commands := map[string][]string{
		"apt:update": {"apt-get update"}, "dnf:update": {"dnf makecache --assumeyes"},
		"zypper:update": {"zypper --non-interactive refresh"}, "xbps:update": {"xbps-install --sync"},
		"eopkg:update": {"eopkg update-repo"}, "emerge:update": {"emerge --ask=n --sync"}, "apk:update": {"apk update"},
		"apt:upgrade": {"apt-get update", "apt-get install --only-upgrade -y"},
		"dnf:upgrade": {"dnf upgrade --assumeyes"}, "zypper:upgrade": {"zypper --non-interactive update"},
		"xbps:upgrade": {"xbps-install --yes --update"}, "eopkg:upgrade": {"eopkg upgrade --yes-all"},
		"snap:upgrade": {"snap refresh"}, "nixpkgs:upgrade": {"nix-env --upgrade"}, "mas:upgrade": {"mas upgrade"},
		"winget:update": {"winget source update"}, "winget:upgrade": {"winget upgrade"},
	}
	result := append([]string(nil), commands[op.manager+":"+op.args[0]]...)
	if op.manager == "apt" && interaction.IsInteractiveMode() {
		for i := range result {
			result[i] = strings.Replace(result[i], "apt-get update", "apt update", 1)
		}
	}
	if len(op.args) > 1 && len(result) > 0 {
		for _, pkg := range op.args[1:] {
			result[len(result)-1] += " " + strconv.Quote(pkg)
		}
	}
	return result
}
