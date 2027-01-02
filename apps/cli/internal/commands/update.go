package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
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
	source   string
	args     []string
	preview  []string
	// items carries provider-owned catalog items (opt.Config) for providers
	// whose plugins take structured items; the plugin resolves what to upgrade.
	items []json.RawMessage
	// apps are the catalog apps an upgrade covers.
	apps []maintainedApp
	// app and step are set for an app a plugin step installs: step is its
	// options.upgrade_command.
	app  string
	step string
}

// maintainedApp is an app of an upgrade, with the request items that stand for
// it: its packages, or its own name when it goes as one provider item.
type maintainedApp struct {
	app   types.CrossPlatformApp
	items []string
}

// label names the operation in results: the app for a plugin step, otherwise
// the package manager.
func (op packageMaintenanceOperation) label() string {
	if op.step != "" {
		return op.app
	}
	return op.manager
}

// hookUpgrade reruns the install hooks of a hook-driven entry.
type hookUpgrade struct {
	app types.CrossPlatformApp
	// from is the version recorded at install, or "" when none was.
	from, to string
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

func newPackageMaintenanceCmdWithRepo(action string, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) *cobra.Command {
	cmd := &cobra.Command{
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		Use:         action + " [apps...]", Short: "Refresh package metadata for configured applications",
		Long:    "Refresh repository metadata once per selected package manager. No packages are upgraded. With no selection, use configured applications (or catalog defaults).",
		Example: "  devex update git\n  devex update git --dry-run\n  devex update --non-interactive",
		Args:    cobra.ArbitraryArgs, SilenceUsage: true,
	}
	if action == "upgrade" {
		cmd.Short = "Upgrade packages for configured applications"
		cmd.Example = "  devex upgrade TypeScript\n  devex upgrade --categories \"Programming Languages\" --dry-run\n  devex upgrade --non-interactive"
		cmd.Long = "Upgrade only packages belonging to selected applications. With no selection, use configured applications (or catalog defaults). An application pinned by the catalog is reinstalled when the installed version differs from the pin. On Windows, winget uses the configured source or selects the community repository or Microsoft Store by package ID. Managers without safe selected-package upgrades fail explicitly; no system-wide upgrade is substituted."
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
		// An application that a saved choice left out isn't there to maintain,
		// unless it was installed before.
		choices, err := channels.ConflictChoices(viper.GetViper())
		if err != nil {
			return err
		}
		absent := slices.DeleteFunc(slices.Clone(choices), func(c channels.ConflictChoice) bool {
			return channels.InstalledChannelForApp(repo, types.CrossPlatformApp{Name: c.LeaveOut}) != ""
		})
		apps, notes, err := agentapi.ResolveApps(apps, absent, agentapi.WithoutOmitted(apps))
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
		installedVersions := map[string]string{}
		for _, app := range apps {
			var resolved types.CrossPlatformApp
			var resolveErr error
			if repo != nil && channels.InstalledChannelForApp(repo, app) != "" {
				resolved, resolveErr = channels.InstalledDefinition(repo, app)
				if resolveErr == nil {
					installedVersions[resolved.Name] = resolved.SelectedOption().HookVersion()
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
				unresolved = append(unresolved, policyErr)
				continue
			}
			resolvedApps = append(resolvedApps, resolved)
		}
		resolvedApps, skippedFiles := agentapi.FilterFiles(resolvedApps, choices, settings.GetAllApps(), repo)
		for _, note := range slices.Concat(notes, skippedFiles) {
			cmd.Println(note)
		}
		apps = slices.DeleteFunc(resolvedApps, func(app types.CrossPlatformApp) bool {
			if app.SelectedOption().Provider != types.InstallMethodConfig {
				return false
			}
			if action == "upgrade" {
				cmd.Printf("%s installs no package; 'devex install %q' applies a changed configuration\n", app.Name, app.Name)
			}
			return true
		})
		var hookUpgrades []hookUpgrade
		var notices []string
		var hookFailures []error
		if action == "upgrade" {
			apps, hookUpgrades, notices, hookFailures = planHookUpgrades(apps, installedVersions)
		}
		plan, skipped, failures := planPackageMaintenance(action, apps)
		failures = slices.Concat(unresolved, hookFailures, failures)
		for _, notice := range notices {
			cmd.Println(notice)
		}
		for _, name := range skipped {
			cmd.Printf("%s manages its own updates; skipped\n", name)
		}
		for _, failure := range failures {
			cmd.PrintErrln(failure)
		}
		if viper.GetBool("dry-run") {
			var refusals []error
			if plan, refusals, err = acceptedMaintenance(cmd.Context(), action, plan, settings.Plugins); err != nil {
				return err
			}
			for _, refusal := range refusals {
				cmd.PrintErrln(refusal)
			}
			failures = append(failures, refusals...)
		}
		for _, op := range plan {
			cmd.Println("Plugin invocation: " + maintenanceInvocation(op))
			for _, line := range op.preview {
				cmd.Println(line)
			}
		}
		for _, upgrade := range hookUpgrades {
			cmd.Println("Install hooks: " + upgrade.describe())
		}
		if viper.GetBool("dry-run") {
			return maintenanceFailures(action, failures)
		}
		ctx := cmd.Context()
		if !interaction.IsInteractiveMode() {
			ctx = sdk.WithUnattended(ctx)
		}
		failures = append(failures, runHookUpgrades(ctx, cmd, hookUpgrades, settings, repo, provider)...)
		if len(plan) == 0 {
			return maintenanceFailures(action, failures)
		}
		executor, err := maintenanceExecutor(cmd.Context(), provider)
		if err != nil {
			return errors.Join(maintenanceFailures(action, failures), err)
		}
		for _, op := range plan {
			if err := ctx.Err(); err != nil {
				failures = append(failures, err)
				break
			}
			req, reqErr := checkedMaintenanceRequest(ctx, executor, op)
			if reqErr != nil {
				failure := fmt.Errorf("%s %s: %w", op.label(), action, reqErr)
				cmd.PrintErrln(failure)
				failures = append(failures, failure)
				continue
			}
			// Plugins ignore item fields they do not know, so catalog items are
			// checked against the installed plugin before it runs.
			if len(op.items) > 0 {
				valid, _, rejected, validateErr := installers.ValidateProviderRequest(ctx, executor, op.plugin(), req)
				rejections := []error{validateErr}
				for i := range req.Items {
					if result, ok := rejected[i]; ok {
						rejections = append(rejections, fmt.Errorf("%s: %s", result.Item, result.Error))
					}
				}
				if err := errors.Join(rejections...); err != nil {
					failure := fmt.Errorf("%s %s: %w", op.label(), action, err)
					cmd.PrintErrln(failure)
					failures = append(failures, failure)
				}
				if validateErr != nil || len(valid.Items) == 0 {
					continue
				}
				// The check can have updated the plugin.
				if _, err := checkedMaintenanceRequest(ctx, executor, op); err != nil {
					failure := fmt.Errorf("%s %s: %w", op.label(), action, err)
					cmd.PrintErrln(failure)
					failures = append(failures, failure)
					continue
				}
				req = valid
			}
			response, err := executor.RunPluginWithIO(ctx, op.plugin(), req, sdk.OperationIO{Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()})
			// Also after a failure, for the apps that were upgraded before it.
			recordUpgrades(ctx, cmd, repo, op, response)
			if err == nil {
				err = response.Err()
			}
			if err != nil {
				failure := fmt.Errorf("%s %s: %w", op.label(), action, err)
				cmd.PrintErrln(failure)
				failures = append(failures, failure)
				continue
			}
			reportMaintenance(cmd, op, action, response)
		}
		return maintenanceFailures(action, failures)
	}
	return cmd
}

// currentDownloadPin returns the catalog's current entry for an installed
// download-provider channel (curlpipe, deb, appimage), so a changed url,
// checksum or hook version reaches the plugin or hooks, which reinstall when
// it differs from what was recorded. A plugin step also uses the current
// entry, whose upgrade_command an older installed definition may lack. Other
// providers keep the installed definition, except that the catalog decides
// whether the app updates itself. A channel the catalog no longer offers keeps
// the installed definition.
func currentDownloadPin(catalog, installed types.CrossPlatformApp) types.CrossPlatformApp {
	selected := installed.SelectedOption()
	current, err := catalog.WithChannel(installed.SelectedChannel())
	if err != nil || current.SelectedOption().Provider != selected.Provider {
		return installed
	}
	if selected.Provider == "winget" && current.SelectedOption().SystemRequirements.DockerDesktop {
		// An older Docker receipt can predate the winget license safeguard. It
		// still decides the scope, or winget could look for another copy.
		_, key, err := maintenancePackages(selected)
		if err != nil {
			return installed
		}
		current.Install = slices.Clone(current.Install)
		for i := range current.Install {
			if strings.EqualFold(current.Install[i].ChannelName(), selected.ChannelName()) {
				current.Install[i].Scope = strings.TrimPrefix(key.scope, "--scope=")
				if key.source != "" {
					config, options := map[string]any{}, map[string]any{}
					maps.Copy(config, current.Install[i].Config)
					if declared, ok := config["options"].(map[string]any); ok {
						maps.Copy(options, declared)
					}
					options["flags"] = []string{"--source=" + key.source}
					config["options"] = options
					current.Install[i].Config = config
				}
			}
		}
		return current
	}
	if selected.Provider == types.InstallMethodVendor && types.CatalogOS() == "windows" {
		// The installer that is newer now still updates the copy that is there.
		current.Install = slices.Clone(current.Install)
		for i := range current.Install {
			if strings.EqualFold(current.Install[i].ChannelName(), selected.ChannelName()) {
				current.Install[i] = current.Install[i].KeepingScope(selected.Scope)
			}
		}
		return current
	}
	if selected.Provider == types.InstallMethodPlugin || providers.Policy(selected.Provider).RefreshPin {
		return current
	}
	installed.Install = slices.Clone(installed.Install)
	for i := range installed.Install {
		if installed.Install[i].ChannelName() == selected.ChannelName() {
			installed.Install[i].SelfUpdating = current.SelectedOption().SelfUpdating
		}
	}
	return installed
}

// planHookUpgrades takes the hook-driven entries out of apps and decides each
// one from the version its hooks install (options.version) and the version
// recorded when DevEx installed it. notices explain the entries left alone.
func planHookUpgrades(apps []types.CrossPlatformApp, installedVersions map[string]string) (rest []types.CrossPlatformApp, upgrades []hookUpgrade, notices []string, failures []error) {
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.SelfUpdating || !opt.IsHookDrivenCurlpipe() {
			rest = append(rest, app)
			continue
		}
		from, to := installedVersions[app.Name], opt.HookVersion()
		switch {
		case !presence.BinaryInstalled(opt):
			notices = append(notices, fmt.Sprintf("%s is not installed; nothing to upgrade", app.Name))
		case to == "":
			failures = append(failures, fmt.Errorf("%s: its install hooks declare no version, so DevEx can't tell whether a newer one is available; to get the current release, run 'devex uninstall --app %q --keep-data' and then 'devex install %q'", app.Name, app.Name, app.Name))
		case from == to:
			notices = append(notices, fmt.Sprintf("%s is already at %s, the version the catalog pins", app.Name, to))
		default:
			upgrades = append(upgrades, hookUpgrade{app: app, from: from, to: to})
		}
	}
	return rest, upgrades, notices, failures
}

func (u hookUpgrade) describe() string {
	from := u.from
	if from == "" {
		from = "an unrecorded version"
	}
	return fmt.Sprintf("%s: %s -> %s", u.app.Name, from, u.to)
}

// runHookUpgrades installs each entry again through the install lifecycle, so
// organization policy, system requirements, sudo and hook checks all apply.
// The hooks keep the old version working until the new one is in place, and
// the recorded version changes only after they succeed, so a failed upgrade is
// retried by the next one.
func runHookUpgrades(ctx context.Context, cmd *cobra.Command, upgrades []hookUpgrade, settings config.CrossPlatformSettings, repo types.Repository, provider pluginBootstrapProvider) []error {
	if len(upgrades) == 0 {
		return nil
	}
	if err := prepareApplicationInstallers(ctx, provider); err != nil {
		cmd.PrintErrln(err)
		return []error{err}
	}
	var failures []error
	var upgraded []types.CrossPlatformApp
	for _, upgrade := range upgrades {
		err := ctx.Err()
		if err == nil {
			err = authorizeApplicationInstall(ctx, []types.CrossPlatformApp{upgrade.app}, false)
		}
		if err == nil {
			err = installApplication(ctx, upgrade.app, settings, repo)
		}
		if err == nil {
			err = inventory.RegisterInstalled(ctx, repo, upgrade.app, func(recErr error) {
				log.Warn("Could not record the installed version", "app", upgrade.app.Name, "error", recErr)
			})
		}
		if err == nil {
			err = tui.RecordLifecycle(repo, upgrade.app.Name, true)
		}
		if err != nil {
			failure := fmt.Errorf("%s upgrade to %s: %w", upgrade.app.Name, upgrade.to, err)
			cmd.PrintErrln(failure)
			failures = append(failures, failure)
			continue
		}
		upgraded = append(upgraded, upgrade.app)
		cmd.Printf("Upgraded %s\n", upgrade.describe())
	}
	if cleanupErr := tui.RemoveOldStartupLines(ctx, repo, settings, upgraded, func(line string) { cmd.Println(line) }); cleanupErr != nil {
		log.Warn("Could not remove old startup lines", "error", cleanupErr)
		cmd.PrintErrf("Warning: could not remove old startup lines: %v\n", cleanupErr)
	}
	return failures
}

// recordUpgrades refreshes the install record of each app that a plugin
// upgraded, so that inventory compares with the version installed now. An app
// counts when any of its packages was upgraded.
func recordUpgrades(ctx context.Context, cmd *cobra.Command, repo types.Repository, op packageMaintenanceOperation, response sdk.Response) {
	for _, maintained := range op.apps {
		for _, item := range maintained.items {
			result, ok := response.ResultFor(item)
			if !ok || result.Status != sdk.StatusUpgraded {
				continue
			}
			if err := inventory.RecordUpgrade(ctx, repo, maintained.app, sdk.InstalledChecksum(result)); err != nil {
				cmd.PrintErrf("Warning: could not record the upgrade of %s: %v\n", maintained.app.Name, err)
			}
			break
		}
	}
}

// reportMaintenance says what a plugin did for each item. An item that was
// missing or already current is named, and success is claimed only when the
// operation covered something else.
func reportMaintenance(cmd *cobra.Command, op packageMaintenanceOperation, action string, response sdk.Response) {
	unchanged := 0
	for _, result := range response.Results {
		switch result.Status {
		case sdk.StatusNotInstalled:
			cmd.Printf("%s is not installed; nothing to upgrade\n", result.Item)
		case sdk.StatusAlreadyInstalled:
			cmd.Printf("%s is already up to date\n", result.Item)
		case sdk.StatusSkipped:
			cmd.Printf("%s was not upgraded\n", result.Item)
		default:
			continue
		}
		unchanged++
	}
	if unchanged == 0 || unchanged < len(response.Results) {
		cmd.Printf("%s %s succeeded\n", op.label(), action)
	}
}

// plugin returns the name of the plugin the operation runs.
func (op packageMaintenanceOperation) plugin() string {
	return providers.PluginPrefix + op.manager
}

func maintenanceInvocation(op packageMaintenanceOperation) string {
	parts := make([]string, 0, 1+len(op.args))
	parts = append(parts, "devex-plugin-package-manager-"+op.manager)
	for _, arg := range op.args {
		if op.step != "" {
			arg = pluginschema.RedactFlagValue(arg)
		}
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
	source     string
	structured bool
}

func planPackageMaintenance(action string, apps []types.CrossPlatformApp) ([]packageMaintenanceOperation, []string, []error) {
	grouped := map[maintenanceGroupKey][]string{}
	structured := map[maintenanceGroupKey][]json.RawMessage{}
	maintained := map[maintenanceGroupKey][]maintainedApp{}
	var steps []packageMaintenanceOperation
	var skipped []string
	var failures []error
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.SelfUpdating {
			skipped = append(skipped, app.Name)
			continue
		}
		if opt.Provider == types.InstallMethodPlugin {
			step, err := planPluginStep(app.Name, opt.UpgradeCommand())
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if action == "upgrade" {
				steps = append(steps, step)
				continue
			}
			// The metadata to refresh belongs to the manager the step upgrades with.
			if !slices.Contains(providers.Policy(step.manager).Maintenance, action) {
				failures = append(failures, fmt.Errorf("%s: manager %q does not support safe %s through this CLI", app.Name, step.manager, action))
				continue
			}
			grouped[maintenanceGroupKey{manager: step.manager}] = nil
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
		// winget upgrades plain packages. Docker Desktop goes as a whole item, so an
		// installed plugin that does not know leave_terms refuses it.
		if (policy.UpgradeItem || opt.SystemRequirements.DockerDesktop) && types.HasStructuredProviderFields(opt.Config) {
			raw, err := installers.BuildOptionItem(app.Name, opt)
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
				continue
			}
			// Download providers decide from the artifact pin whether the
			// catalog entry changed and reinstall only then.
			key := maintenanceGroupKey{manager: opt.Provider, structured: true}
			if opt.Scope != "" {
				key.scope = "--scope=" + opt.Scope
			}
			grouped[key] = append(grouped[key], app.Name)
			structured[key] = append(structured[key], raw)
			maintained[key] = append(maintained[key], maintainedApp{app: app, items: []string{app.Name}})
			continue
		}
		if policy.RefreshPin {
			failures = append(failures, fmt.Errorf("%s: the %s option has no url to upgrade from", app.Name, opt.Provider))
			continue
		}
		packages, key, err := maintenancePackages(opt)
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
		grouped[key] = append(grouped[key], packages...)
		maintained[key] = append(maintained[key], maintainedApp{app: app, items: packages})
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
		if keys[i].source != keys[j].source {
			return keys[i].source < keys[j].source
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
		if key.source != "" {
			args = append(args, "--source="+key.source)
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
			source:   key.source,
			args:     args,
			items:    structured[key],
			apps:     maintained[key],
		})
	}
	return append(plan, steps...), skipped, failures
}

// planPluginStep plans the options.upgrade_command of an app that a plugin
// step installs.
func planPluginStep(app, command string) (packageMaintenanceOperation, error) {
	if strings.TrimSpace(command) == "" {
		return packageMaintenanceOperation{}, fmt.Errorf("%s: a plugin step installs it and declares no upgrade_command, so DevEx can't upgrade it", app)
	}
	plugin, args, err := types.ParsePluginCommand(command)
	if err != nil {
		return packageMaintenanceOperation{}, fmt.Errorf("%s: %w", app, err)
	}
	manager, ok := strings.CutPrefix(plugin, providers.PluginPrefix)
	if !ok {
		return packageMaintenanceOperation{}, fmt.Errorf("%s: upgrade_command must name a %s plugin, got %q", app, providers.PluginPrefix+"*", plugin)
	}
	return packageMaintenanceOperation{manager: manager, command: args[0], args: args, app: app, step: command}, nil
}

// previewMaintenance answers checkedMaintenanceRequest from the plugins on this
// machine, because a dry run installs and updates none.
type previewMaintenance struct{ *bootstrap.PreviewPlugins }

func (p previewMaintenance) EnsureMaintenancePlugin(_ context.Context, name string) (sdk.PluginMetadata, error) {
	return p.Metadata(name, "")
}

func (p previewMaintenance) EnsurePluginVersionWithContext(_ context.Context, name, minVersion string) (sdk.PluginMetadata, error) {
	return p.Metadata(name, minVersion)
}

func (p previewMaintenance) RunPluginWithIO(ctx context.Context, name string, req sdk.Request, streams sdk.OperationIO) (sdk.Response, error) {
	return p.DryRun(ctx, name, req, sdk.PluginRunOptions{IO: streams})
}

// acceptedMaintenance asks the installed plugins about each operation of a dry
// run. It returns the operations they accept, and why they refuse the others
// or single items. An operation that no plugin can describe is accepted.
func acceptedMaintenance(ctx context.Context, action string, plan []packageMaintenanceOperation, settings map[string]map[string]any) (accepted []packageMaintenanceOperation, refusals []error, err error) {
	previews, previewErr := bootstrap.NewPreviewPlugins(false)
	if previewErr != nil {
		log.Debug("Plugins can't describe this dry run", "error", previewErr)
		return plan, nil, nil
	}
	needs := map[string][]string{}
	for _, op := range plan {
		needs[op.plugin()] = append(needs[op.plugin()], "")
	}
	previews.Prepare(ctx, needs)
	for _, op := range plan {
		reasons, whole := maintenanceRefusals(ctx, previews, &op, settings)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		for _, reason := range reasons {
			refusals = append(refusals, fmt.Errorf("%s %s: %s", op.label(), action, reason))
		}
		if !whole {
			accepted = append(accepted, op)
		}
	}
	return accepted, refusals, nil
}

// maintenanceRefusals returns why op's plugin refuses it, and whether it
// refuses all of it.
func maintenanceRefusals(ctx context.Context, previews *bootstrap.PreviewPlugins, op *packageMaintenanceOperation, settings map[string]map[string]any) (reasons []string, whole bool) {
	meta, err := previews.Metadata(op.plugin(), "")
	if err != nil || op.step == "" && meta.Catalog == nil {
		return nil, false // the real run installs or updates it first
	}
	req, err := checkedMaintenanceRequest(ctx, previewMaintenance{previews}, *op)
	if errors.Is(err, bootstrap.ErrPluginNotInstalled) {
		return nil, false
	}
	if err != nil {
		return []string{err.Error()}, true
	}
	ctx, cancel := context.WithTimeout(ctx, describeInstallTimeout)
	defer cancel()
	items := installpreview.ItemNames(req)
	redact := installpreview.Redactor(req, settings)
	description, err := previews.Describe(ctx, op.plugin(), req)
	if reason := refusedReason(installpreview.Refusal(err, redact, items...)); reason != "" {
		return []string{reason}, true
	}
	op.previewVendor(description, redact)
	refused := installpreview.NotedRefusals(description, redact, items...)
	for _, item := range items {
		if reason := refused[item]; reason != "" {
			reasons = append(reasons, item+": "+reason)
		}
	}
	return reasons, len(reasons) > 0 && len(reasons) == len(items)
}

// A Windows vendor upgrade can ask for administrator rights when the
// download is newer. Include the same checks and notes as an install.
func (op *packageMaintenanceOperation) previewVendor(description sdk.Description, redact func(string) string) {
	if types.CatalogOS() != "windows" || op.manager != types.InstallMethodVendor {
		return
	}
	var changes installChanges
	changes.addDownloads(description.Downloads, true, map[string]bool{}, redact)
	op.preview = changes.sideLines
	for _, note := range description.Notes {
		op.preview = append(op.preview, terminalText(redact(note)))
	}
}

// Registry metadata supports planning. The executable must independently
// confirm that the operation is safe for the requested scope.
func checkedMaintenanceRequest(ctx context.Context, executor packageMaintenanceExecutor, op packageMaintenanceOperation) (sdk.Request, error) {
	name := op.plugin()
	meta, err := executor.EnsureMaintenancePlugin(ctx, name)
	if err != nil {
		return sdk.Request{}, fmt.Errorf("plugin_unavailable: %s: %w", name, err)
	}
	if err := sdk.CheckAPIVersion(name, meta.APIVersion); err != nil {
		return sdk.Request{}, err
	}
	if op.step != "" {
		return pluginStepRequest(ctx, executor, op, meta)
	}
	if meta.Catalog == nil {
		return sdk.Request{}, providers.MissingPolicyError(op.manager)
	}
	if meta.Name != name || !meta.HasCommand(op.command) || !slices.Contains(meta.Catalog.Maintenance, op.command) {
		return sdk.Request{}, fmt.Errorf("%s does not declare safe %s", name, op.command)
	}
	return maintenanceRequest(op)
}

// pluginStepRequest builds the request for an app's upgrade_command. The
// catalog entry chose the command, so the plugin only has to offer it; a
// plugin that can't upgrade safely says why itself.
func pluginStepRequest(ctx context.Context, executor packageMaintenanceExecutor, op packageMaintenanceOperation, meta sdk.PluginMetadata) (sdk.Request, error) {
	_, minVersion, req, err := installers.BuildPluginCommandRequest(op.step)
	if err != nil {
		return sdk.Request{}, err
	}
	if minVersion != "" {
		if ensurer, ok := executor.(interface {
			EnsurePluginVersionWithContext(context.Context, string, string) (sdk.PluginMetadata, error)
		}); ok {
			if meta, err = ensurer.EnsurePluginVersionWithContext(ctx, op.plugin(), minVersion); err != nil {
				return sdk.Request{}, err
			}
		}
	}
	if !meta.HasCommand(op.command) {
		return sdk.Request{}, fmt.Errorf("%s has no %s command", op.plugin(), op.command)
	}
	return req, nil
}

func maintenanceRequest(op packageMaintenanceOperation) (sdk.Request, error) {
	req := sdk.NewRequest(op.command)
	if op.scope != "" {
		req.Options.Scope = op.scope
	}
	optMap := map[string]any{}
	if op.scope != "" && providers.Policy(op.manager).ScopeOption != "" {
		optMap["scope"] = op.scope
	}
	if op.source != "" {
		optMap["source"] = op.source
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

// maintenancePackages keeps the declared scope and winget source and omits install-only
// options. A kind selection cannot be expressed by a package name alone.
func maintenancePackages(opt types.InstallOption) ([]string, maintenanceGroupKey, error) {
	group := maintenanceGroupKey{manager: opt.Provider}
	// Package upgrades omit the provider section, so the plugin cannot enforce this itself.
	if opt.IsVisualStudio() && opt.Scope != "system" {
		return nil, group, errors.New("to upgrade Visual Studio, set scope: system on the install option and run DevEx from a terminal opened with Run as administrator")
	}
	request, err := opt.ResolvePackages()
	if err != nil {
		return nil, group, err
	}
	policy := providers.Policy(opt.Provider)
	for _, flag := range request.Options {
		key, value, _ := strings.Cut(flag, "=")
		if key == policy.Selector {
			// A kind-specific upgrade cannot safely fall back to a package upgrade.
			return nil, group, fmt.Errorf("unsafe package identifier: cannot upgrade with %s", key)
		}
		if opt.Provider == "winget" && key == "--source" {
			if group.source != "" {
				return nil, group, errors.New("specify only one winget --source")
			}
			group.source = value
			continue
		}
		if key != policy.ScopeOption {
			continue
		}
		if group.scope != "" && group.scope != flag {
			_, previous, _ := strings.Cut(group.scope, "=")
			return nil, group, fmt.Errorf("conflicting %s values %q and %q", key, previous, value)
		}
		group.scope = flag
	}
	if group.scope == "" && opt.Scope != "" {
		group.scope = "--scope=" + opt.Scope
	}
	return request.Packages, group, nil
}
