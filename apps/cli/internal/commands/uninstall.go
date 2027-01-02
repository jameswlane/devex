package commands

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func NewUninstallCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var (
		appName          string
		apps             []string
		category         string
		all              bool
		force            bool
		keepConfig       bool
		keepData         bool
		removeDockerData bool
		removeOrphans    bool
		cascade          bool
		backup           bool
		stopServices     bool
		cleanupSystem    bool
	)

	forgetConflicts := []string{"app", "apps", "category", "all", "keep-config", "keep-data", "remove-docker-data", "remove-orphans", "cascade", "backup", "stop-services", "cleanup-system"}
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Uninstall applications from your development environment",
		Long: `The uninstall command removes applications using their saved installation definitions or the current catalog.

It supports uninstalling:
  • Individual applications by name
  • Multiple applications at once
  • Applications by category
  • All applications (with confirmation)

The uninstall process includes:
  • Removing the application via the appropriate package manager
  • Putting back configuration files the install replaced, and removing its
    copies and shell startup lines (optional)
  • Removing dependencies that are no longer needed (optional)
  • Updating the local installation database

Safety features:
  • Confirmation prompts for destructive operations
  • Options to preserve configuration and data
  • Keep third-party repositories DevEx did not install. For one DevEx added,
    remove its applications first or together, or use --force to keep the apps
    without their repository.`,
		Example: `  # Uninstall a specific application
  devex uninstall --app curl

  # Preview clearing a stale record without running a package manager
  devex uninstall --forget curl --dry-run

  # Clear the record and saved definition only
  devex uninstall --forget curl

  # Uninstall multiple applications
  devex uninstall --apps "git,docker,curl"

  # Uninstall by category
  devex uninstall --category "Development Tools"

  # Force uninstall without confirmation
  devex uninstall --app mysql --force

  # Uninstall but keep configuration files
  devex uninstall --app "Visual Studio Code" --keep-config

  # Uninstall Docker and permanently delete its Linux images, containers and volumes
  devex uninstall --app Docker --remove-docker-data`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if repo == nil {
				return errors.New("cannot uninstall applications: inventory unavailable")
			}
			if name := viper.GetString("forget"); name != "" || cmd.Flags().Changed("forget") {
				// DEVEX_FORGET can select this path without setting the flag.
				for _, flag := range forgetConflicts {
					if cmd.Flags().Changed(flag) {
						return fmt.Errorf("--forget cannot be combined with --%s", flag)
					}
				}
				return forgetUninstallRecord(cmd, repo, name, viper.GetBool("force"))
			}
			names := agentapi.SplitNames(apps)
			if appName != "" {
				names = []string{strings.TrimSpace(appName)}
			}
			return runUninstall(cmd.Context(), names, category, all, force, keepConfig, keepData, removeOrphans, cascade, backup, stopServices, cleanupSystem, removeDockerData, repo, settings, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}

	cmd.Flags().String("forget", "", "Clear only the tracking record and saved definition for an application; never run a package manager")
	_ = viper.BindPFlag("forget", cmd.Flags().Lookup("forget"))
	cmd.Flags().StringVar(&appName, "app", "", "Name of the application to uninstall")
	cmd.Flags().StringSliceVar(&apps, "apps", []string{}, "List of applications to uninstall (comma-separated)")
	cmd.Flags().StringVar(&category, "category", "", "Uninstall all applications in a category (case-insensitive)")
	cmd.Flags().BoolVar(&all, "all", false, "Uninstall all applications (requires confirmation)")
	cmd.Flags().BoolVar(&force, "force", false, "Skip confirmation prompts")
	_ = viper.BindPFlag("force", cmd.Flags().Lookup("force"))
	cmd.Flags().BoolVar(&keepConfig, "keep-config", false, "Keep configuration files and shell startup lines")
	cmd.Flags().BoolVar(&removeDockerData, "remove-docker-data", false, "Permanently delete Docker's images, containers and volumes: /var/lib/docker and /var/lib/containerd on Linux (/var/lib/containerd is kept if containerd remains), or the data that Docker Desktop's uninstaller deletes on Windows. Without it, data is kept")
	cmd.Flags().BoolVar(&keepData, "keep-data", false, "Keep user data and databases")
	cmd.Flags().BoolVar(&removeOrphans, "remove-orphans", false, "Remove orphaned dependencies")
	cmd.Flags().BoolVar(&cascade, "cascade", false, "Allow noncritical dependency conflicts (select dependents explicitly)")
	cmd.Flags().BoolVar(&backup, "backup", false, "Back up configuration and data files first, and do not uninstall an application whose backup fails")
	cmd.Flags().BoolVar(&stopServices, "stop-services", false, "Stop services before uninstalling")
	cmd.Flags().BoolVar(&cleanupSystem, "cleanup-system", false, "Clean up system files (service files, desktop files, icons)")

	for _, flag := range forgetConflicts {
		cmd.MarkFlagsMutuallyExclusive("forget", flag)
	}
	cmd.MarkFlagsMutuallyExclusive("remove-docker-data", "keep-data")
	cmd.MarkFlagsMutuallyExclusive("app", "apps", "category", "all")
	return cmd
}

// forgetUninstallRecord intentionally bypasses catalog resolution and all installer
// operations: even an unreadable saved definition must be recoverable.
func forgetUninstallRecord(cmd *cobra.Command, repo types.Repository, name string, force bool) error {
	if err := cmd.Context().Err(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("--forget requires an application name")
	}
	app, err := repo.GetApp(name)
	if err != nil || app == nil {
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("failed to read installation record for %s: %w", name, err)
		}
		return fmt.Errorf("application %q is not tracked by DevEx", name)
	}
	// Use the stored spelling for repositories whose lookup is case-insensitive.
	name = app.Name
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Would clear the tracking record and saved definition for %s; packages, services, configuration and data are kept.\n", name)
	if viper.GetBool("dry-run") {
		return nil
	}
	if !force && interaction.IsInteractiveMode() {
		fmt.Fprint(out, "Clear these DevEx records? (y/N): ")
		response, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("failed to read confirmation: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(response), "y") {
			fmt.Fprintln(out, "Forget cancelled.")
			return nil
		}
	}
	if err := cmd.Context().Err(); err != nil {
		return err
	}
	if err := clearUninstallRecords(repo, name); err != nil {
		return fmt.Errorf("failed to forget %s: %w", name, err)
	}
	fmt.Fprintf(out, "Cleared DevEx records for %s.\n", name)
	return nil
}

var (
	getUninstallInstaller  = installers.GetInstaller
	removeOrphanedPackages = handleOrphanRemoval
	removeDockerDataFiles  = cleanupDockerData
	procNetUnixPath        = "/proc/net/unix"
)

// missingPackagesReporter is implemented by installers that can name which of
// an app's packages are absent and drop them from a removal command.
type missingPackagesReporter interface {
	MissingPackages(command string) ([]string, error)
	WithoutPackages(command, probe string, absent []string) (string, error)
}

// removalTarget is what uninstalling app removes. The preview, the conflict
// check, the installed check and the removal all use it.
type removalTarget struct {
	app types.AppConfig
	// structured means the plugin removes app's catalog item itself and never
	// sees its uninstall_command, so command is empty.
	structured bool
	command    string
	packages   []string
	// present holds the packages the installed check found; nil when it found
	// all of them or cannot tell them apart.
	present map[string]bool
}

func newRemovalTarget(ctx context.Context, app types.AppConfig) removalTarget {
	method := app.InstallMethod
	if method == "script" || method == types.InstallMethodPlugin || providers.Policy(method).ScriptDownload {
		return removalTarget{app: app, command: app.UninstallCommand}
	}
	// Without a plugin bootstrap, such as in a dry run, only the provider's
	// manifest says whether its plugin takes catalog items.
	provider, _ := providers.Lookup(method)
	opt := types.InstallOption{Provider: method, Config: app.ProviderConfig}
	if installers.UsesStructuredProviderItem(ctx, method, app.ProviderConfig) || opt.UsesStructuredItem(func(string) bool { return provider.ItemSchema }) {
		return removalTarget{app: app, structured: true, packages: opt.Packages()}
	}
	if method == types.InstallMethodConfig {
		return removalTarget{app: app}
	}
	command := packageRemovalCommand(app)
	target := removalTarget{app: app, command: command}
	if request, err := types.ReadPackageInstall(method, command, nil, nil); err == nil {
		target.packages = request.Packages
	}
	return target
}

func removalTargets(ctx context.Context, apps []types.AppConfig) []removalTarget {
	targets := make([]removalTarget, len(apps))
	for i, app := range apps {
		targets[i] = newRemovalTarget(ctx, app)
	}
	return targets
}

// configures reports whether app installed no package, so that an uninstall only
// takes back its files and hooks.
func (target removalTarget) configures() bool {
	return target.app.InstallMethod == types.InstallMethodConfig
}

func (target removalTarget) preview() string {
	if target.configures() {
		return "it installed no package"
	}
	if target.app.InstallMethod == types.InstallMethodPlugin && target.command != "" {
		return pluginschema.RedactFlagValues(target.command)
	}
	if !target.structured {
		return target.command
	}
	if len(target.packages) == 0 {
		return "package-manager-" + target.app.InstallMethod + " removes its catalog item"
	}
	return "remove " + strings.Join(target.packages, " ")
}

// An installed plugin can preview what only it knows: winget's the actual quiet
// uninstaller, and a vendor download's whether DevEx installed the application.
func (target removalTarget) previewRemoval(ctx context.Context, plugins installers.WingetDescriber) (string, error) {
	app := target.app
	studio := target.visualStudio()
	if !studio && !(types.InstallOption{Provider: app.InstallMethod}).StatesItsChanges() {
		return target.preview(), nil
	}
	raw, err := installers.BuildOptionItem(app.Name, types.InstallOption{Provider: app.InstallMethod, Config: app.ProviderConfig})
	if err != nil {
		return "", err
	}
	req := sdk.NewRequest(sdk.CommandUninstall)
	req.Items = append(req.Items, raw)
	req.Options.Scope = app.InstallScope
	ctx, cancel := context.WithTimeout(ctx, describeInstallTimeout)
	defer cancel()
	if plugins == nil {
		plugins, err = bootstrap.NewPluginBootstrap(true)
		if err != nil {
			return "", err
		}
	}
	if !studio {
		desc, err := plugins.DescribePlugin(ctx, "package-manager-"+app.InstallMethod, req)
		if err = installpreview.Refusal(err, terminalText, app.Name); refusedReason(err) != "" {
			return "", err
		}
		lines := []string{target.preview()}
		switch {
		case err != nil:
			log.Debug("A plugin did not describe its removal", "app", app.Name, "error", err)
			lines = append(lines, "Its plugin could not be asked what this removes, or whether DevEx installed it.")
		case len(desc.Actions) == 0:
			lines[0] = "nothing to remove"
		}
		for _, note := range desc.Notes {
			lines = append(lines, terminalText(note))
		}
		return strings.Join(lines, "\n  "), nil
	}
	desc, err := installers.DescribeVisualStudio(ctx, plugins, req)
	if err != nil {
		return "", err
	}
	if desc.AlreadySatisfied && len(desc.Actions) == 0 {
		return "product already absent", nil
	}
	if len(desc.Actions) != 1 || desc.Actions[0].Detail == "" {
		return "", errors.New("winget did not describe the removal command")
	}
	command := desc.Actions[0].Detail
	lines := []string{terminalText(command)}
	for _, note := range desc.Notes {
		if note != command {
			lines = append(lines, terminalText(note))
		}
	}
	return strings.Join(lines, "\n  "), nil
}

func (target removalTarget) visualStudio() bool {
	return (types.InstallOption{Provider: target.app.InstallMethod, Config: target.app.ProviderConfig}).IsVisualStudio()
}

// A partial instance fails the workload probe but the product can still be removed.
func (target removalTarget) removed(installed bool, resp sdk.Response) bool {
	if target.visualStudio() {
		if result, ok := resp.ResultFor(target.app.Name); ok && result.Status == sdk.StatusRemoved {
			return true
		}
	}
	return installed && !uninstallResponseAllAbsent(resp)
}

// Keep the full structured item for source cleanup. A provider may report
// every package removed when only one was present.
func probeUninstallTarget(target *removalTarget, installer types.BaseInstaller, out io.Writer) (bool, error) {
	app := target.app
	if querier, ok := installer.(providerItemQuerier); target.structured && ok {
		if len(target.packages) == 0 {
			return querier.IsInstalledItem(app.Name, app.ProviderConfig)
		}
		opt := types.InstallOption{Config: app.ProviderConfig}
		target.present = make(map[string]bool)
		for _, pkg := range target.packages {
			installed, err := querier.IsInstalledItem(app.Name, opt.WithPackages([]string{pkg}).Config)
			if err != nil {
				return false, err
			}
			if installed {
				target.present[pkg] = true
			}
		}
		return len(target.present) > 0, nil
	}
	reporter, ok := installer.(missingPackagesReporter)
	if !ok {
		return installer.IsInstalled(target.command)
	}
	missing, err := reporter.MissingPackages(target.command)
	if err != nil || len(missing) == 0 {
		return err == nil, err
	}
	target.present = make(map[string]bool)
	for _, pkg := range target.packages {
		if !slices.Contains(missing, pkg) {
			target.present[pkg] = true
		}
	}
	remaining, err := reporter.WithoutPackages(target.command, target.command, missing)
	if err != nil {
		return false, fmt.Errorf("cannot leave out the absent packages %s: %w", strings.Join(missing, ", "), err)
	}
	if remaining == "" {
		return false, nil
	}
	if remaining != target.command {
		fmt.Fprintf(out, "  Already absent: %s; removing the remaining packages\n", strings.Join(missing, ", "))
		target.command = remaining
	}
	return true, nil
}

func resolveUninstallApp(repo types.Repository, settings config.CrossPlatformSettings, name string) (types.AppConfig, error) {
	return tui.ResolveUninstallApp(repo, settings, name)
}

func resolveRequestedUninstall(repo types.Repository, settings config.CrossPlatformSettings, requested string) (types.AppConfig, error) {
	name, err := agentapi.CanonicalAppName(repo, settings, requested)
	if err != nil {
		return types.AppConfig{}, err
	}
	app, err := resolveUninstallApp(repo, settings, name)
	// A repeated --app 'a,b' must not target a slug like a-b after a,b is gone.
	if err == nil && strings.Contains(requested, ",") && !strings.EqualFold(requested, app.Name) {
		return types.AppConfig{}, fmt.Errorf("no application named %q", requested)
	}
	return app, err
}

// catalogEntry returns the application with this name, or else the one that
// installs a package with it.
func catalogEntry(settings config.CrossPlatformSettings, name string) (types.CrossPlatformApp, bool) {
	return tui.CatalogEntry(settings, name)
}

func clearUninstallRecords(repo types.Repository, name string) error {
	return inventory.Untrack(repo, name, func() error {
		var failures []error
		if err := repo.Set("installed-app-definition:"+normalizeInstallLookup(name), ""); err != nil {
			failures = append(failures, fmt.Errorf("failed to clear saved application definition: %w", err))
		}
		if err := repo.Set(inventory.ReceiptKey(name), ""); err != nil {
			failures = append(failures, fmt.Errorf("failed to clear install receipt: %w", err))
		}
		if err := tui.ClearLifecycle(repo, name); err != nil {
			failures = append(failures, fmt.Errorf("failed to clear install state: %w", err))
		}
		return errors.Join(failures...)
	})
}

func uninstallFailuresError(failures []error) error {
	if len(failures) == 0 {
		return nil
	}
	return fmt.Errorf("uninstall failed: %w", errors.Join(failures...))
}

func runUninstall(ctx context.Context, apps []string, category string, all bool, force bool, keepConfig bool, keepData bool, removeOrphans bool, cascade bool, backup bool, stopServices bool, cleanupSystem bool, removeDockerData bool, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer, warnings io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dryRun := viper.GetBool("dry-run")
	// Know the same applications as status, also before devex init writes a
	// configuration, without contacting the registry.
	if err := config.LoadCatalogOffline(ctx, settings); err != nil {
		return fmt.Errorf("load application catalog: %w", err)
	}
	_, mergedSettings, _, err := configuredApplications(ctx, settings)
	if err != nil {
		return fmt.Errorf("failed to load applications from configuration: %w", err)
	}
	settings = mergedSettings
	settings.Verbose = viper.GetBool("verbose")

	yellow := color.New(color.FgYellow).SprintFunc()

	log.Info("Starting uninstall process")

	var appsToUninstall []types.AppConfig
	var failures []error
	resolveTrackedApp := func(tracked types.AppConfig) {
		app, err := resolveUninstallApp(repo, settings, tracked.Name)
		if err != nil {
			failures = append(failures, err)
			return
		}
		appsToUninstall = append(appsToUninstall, app)
	}

	switch {
	case all:
		installedApps, err := repo.ListApps()
		if err != nil {
			return fmt.Errorf("failed to list installed apps: %w", err)
		}
		if len(installedApps) == 0 {
			fmt.Println("No applications are currently installed.")
			return nil
		}
		for _, app := range installedApps {
			resolveTrackedApp(app)
		}

		if !dryRun && !force && len(appsToUninstall) > 0 {
			fmt.Printf("%s You are about to uninstall %d applications:\n", yellow("⚠️"), len(appsToUninstall))
			for _, app := range appsToUninstall {
				fmt.Printf("  • %s (%s)\n", app.Name, app.InstallMethod)
			}
			confirmed, err := askToConfirm(ctx, "\nAre you sure you want to continue? (y/N): ", "--force")
			if err != nil {
				return err
			}
			if !confirmed {
				fmt.Println("Uninstall cancelled.")
				return nil
			}
		}
	case category != "":
		installedApps, err := repo.ListApps()
		if err != nil {
			return fmt.Errorf("failed to list installed apps: %w", err)
		}
		for _, tracked := range installedApps {
			app, err := resolveUninstallApp(repo, settings, tracked.Name)
			if err != nil {
				// Legacy tracking rows contain only a name. Use current metadata, if
				// available, to decide whether this failure belongs to the selection.
				knownCategory := tracked.Category
				if configured, lookupErr := settings.GetApplicationByName(tracked.Name); lookupErr == nil && configured != nil {
					knownCategory = configured.Category
				}
				if strings.EqualFold(knownCategory, category) {
					failures = append(failures, err)
				} else if knownCategory == "" {
					fmt.Printf("%s Skipping %s: category is unknown: %v. Restore its definition or select it with --app.\n", yellow("⚠️"), tracked.Name, err)
				}
				continue
			}
			if strings.EqualFold(app.Category, category) {
				appsToUninstall = append(appsToUninstall, app)
			}
		}
	case len(apps) > 0:
		for _, name := range apps {
			app, err := resolveRequestedUninstall(repo, settings, name)
			if err != nil {
				fmt.Printf("%s %v\n", yellow("⚠️"), err)
				failures = append(failures, err)
				continue
			}
			appsToUninstall = append(appsToUninstall, app)
		}
	default:
		return fmt.Errorf("you must specify --app, --apps, --category, or --all")
	}

	return executeUninstall(ctx, appsToUninstall, failures, uninstallExecution{
		category: category, dryRun: dryRun, force: force, keepConfig: keepConfig, keepData: keepData,
		removeOrphans: removeOrphans, cascade: cascade, backup: backup, stopServices: stopServices,
		cleanupSystem: cleanupSystem, removeDockerData: removeDockerData, settings: settings,
	}, repo, out, warnings)
}

// uninstallExecution selects what executeUninstall does for resolved applications.
type uninstallExecution struct {
	restartNeeded                                               func(string)
	category                                                    string
	dryRun, force, keepConfig, keepData, removeOrphans, cascade bool
	backup, stopServices, cleanupSystem, removeDockerData       bool
	settings                                                    config.CrossPlatformSettings
	// cleanupConfig undoes an application's managed configuration files and
	// passes what it did to emit; configfiles.Cleanup when nil.
	cleanupConfig func(app *types.AppConfig, emit func(string)) error
}

// executeUninstall checks conflicts for already resolved applications and
// removes them. It uses exactly the given definitions and never re-resolves
// them, so a caller that approved a definition controls what is executed.
func executeUninstall(ctx context.Context, appsToUninstall []types.AppConfig, failures []error, opts uninstallExecution, repo types.Repository, out io.Writer, warnings io.Writer) error {
	category, dryRun, force, keepConfig, keepData := opts.category, opts.dryRun, opts.force, opts.keepConfig, opts.keepData
	removeOrphans, cascade, backup, stopServices := opts.removeOrphans, opts.cascade, opts.backup, opts.stopServices
	cleanupSystem, removeDockerData := opts.cleanupSystem, opts.removeDockerData
	cleanupConfig := opts.cleanupConfig
	if cleanupConfig == nil {
		cleanupConfig = func(app *types.AppConfig, emit func(string)) error {
			return configfiles.Cleanup(app.Name, false, emit)
		}
	}
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	if removeDockerData {
		hasDocker := false
		for _, app := range appsToUninstall {
			hasDocker = hasDocker || strings.EqualFold(app.Name, "docker")
		}
		if types.CatalogOS() == "darwin" {
			fmt.Fprintln(warnings, "Warning: --remove-docker-data has no effect on macOS; remove Docker Desktop data manually.")
		} else if !hasDocker {
			fmt.Fprintln(warnings, "Warning: --remove-docker-data has no effect because Docker is not selected for uninstall.")
		}
	}

	if len(appsToUninstall) == 0 {
		if err := uninstallFailuresError(failures); err != nil {
			return err
		}
		if category != "" {
			fmt.Printf("No installed applications found in category '%s'.\n", category)
		} else {
			fmt.Println("No applications to uninstall.")
		}
		return nil
	}

	appsToUninstall = slices.DeleteFunc(slices.Clone(appsToUninstall), func(app types.AppConfig) bool {
		if app.ThirdPartyRepository == nil {
			return false
		}
		receipt, ok := inventory.ReadReceipt(repo, app.Name)
		if ok && receipt.RepositoryAdded {
			return false
		}
		fmt.Fprintf(out, "Keeping %s because DevEx did not install it.\n", terminalText(app.Name))
		return true
	})
	var held []error
	var providerTools map[string]bool
	appsToUninstall, providerTools, held = holdProviderTools(repo, opts.settings, appsToUninstall, force)
	for _, err := range held {
		fmt.Fprintf(out, "%s Not removed: %v\n", yellow("⚠️"), err)
	}
	failures = append(failures, held...)
	if len(appsToUninstall) == 0 {
		return uninstallFailuresError(failures)
	}

	targets := removalTargets(ctx, appsToUninstall)
	fmt.Printf("%s Checking for conflicts...\n", cyan("🔍"))
	if dryRun {
		fmt.Fprintln(out, "Dependents were not checked: a dry run does not query package managers.")
	}
	conflictDetector := NewConflictDetector(repo)
	conflicts := conflictDetector.DetectConflicts(ctx, targets, cascade, dryRun, warnings)
	if len(conflicts) > 0 {
		summary := conflictDetector.SummarizeConflicts(conflicts)

		fmt.Printf("\n%s Detected %d potential conflicts:\n", yellow("⚠️"), summary.TotalConflicts)
		for _, conflict := range conflicts {
			severityColor := yellow
			if conflict.Severity == "critical" {
				severityColor = red
			}
			fmt.Printf("  %s %s: %s\n", severityColor("•"), strings.ToUpper(conflict.Severity), conflict.Description)
			fmt.Printf("    Resolution: %s\n", conflict.Resolution)
		}

		if !summary.CanProceed && !force {
			fmt.Printf("\n%s Cannot proceed due to %d critical conflicts. Use --force to override.\n", red("❌"), summary.CriticalCount)
			failures = append(failures, fmt.Errorf("critical conflicts prevented uninstalling %d application(s)", summary.CriticalCount))
			return uninstallFailuresError(failures)
		}

		if summary.CriticalCount == 0 {
			fmt.Printf("\n%s All conflicts can be resolved automatically or are non-critical.\n", green("✅"))
		}
		fmt.Println()
	}

	// Gate the entire execution loop, including installer lookup, stale-record
	// deletion, backups, services, file cleanup and orphan removal.
	if dryRun {
		previewed := map[string]bool{}
		for _, target := range targets {
			app := target.app
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := cmp.Or(validateExplicitRemoval(app), checkDesktopData(app, removeDockerData)); err != nil {
				fmt.Fprintf(out, "Would not remove %s: %v\n", app.Name, err)
				failures = append(failures, err)
				continue
			}
			command, previewErr := target.previewRemoval(ctx, nil)
			if previewErr != nil {
				fmt.Fprintf(out, "Would not remove %s: %v\n", app.Name, previewErr)
				failures = append(failures, previewErr)
				continue
			}
			if command == "" || app.InstallMethod == "" {
				failures = append(failures, fmt.Errorf("%s: cannot preview uninstall without an install method and uninstall or install command", app.Name))
				continue
			}
			fmt.Fprintf(out, "Would uninstall %s via %s: %s\n", app.Name, app.InstallMethod, command)
			if backup {
				if len(app.CleanupFiles) > 0 && len(getAppServicesForUninstall(&app)) > 0 {
					fmt.Fprintln(out, "  Would stop active services before backing up data")
				}
				fmt.Fprintf(out, "  Would create a backup of %s\n", app.Name)
			}
			if stopServices {
				fmt.Fprintf(out, "  Would stop and disable services: %s\n", strings.Join(getAppServicesForUninstall(&app), ", "))
			}
			if err := previewUserFiles(ctx, repo, opts.settings, app, previewed, keepConfig, out); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
			}
			if !keepData {
				userFiles, err := configfiles.UserFiles(app.Name)
				if err != nil {
					failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
				}
				for _, file := range app.CleanupFiles {
					if held := heldUserFile(file, userFiles); held != "" {
						fmt.Fprintf(out, "  Would keep data: %s, because it holds your file %s\n", file, held)
						continue
					}
					fmt.Fprintf(out, "  Would remove data: %s\n", file)
				}
			}
			previewed[strings.ToLower(app.Name)] = true
			if cleanupSystem && !target.configures() {
				fmt.Fprintf(out, "  Would clean system files and refresh icon cache for %s\n", app.Name)
			}
			if removeDockerData && !target.configures() && runtime.GOOS == "linux" && strings.EqualFold(app.Name, "docker") {
				fmt.Fprintf(out, "  Would permanently delete Docker data in /var/lib/docker and /var/lib/containerd if a Docker Engine package is removed (/var/lib/containerd is kept if containerd is still installed or running after the uninstall)\n")
			}
			fmt.Fprintf(out, "  Would clear installation records for %s (including stale records if absent)\n", app.Name)
		}
		if removeOrphans {
			fmt.Fprintln(out, "Would remove orphaned dependencies after successful removals; exact packages are unavailable until execution")
		}
		fmt.Fprintln(out, "Package status, plugin-specific commands and privileges are unavailable without executing the installer; no plugins were bootstrapped")
		return uninstallFailuresError(failures)
	}

	fmt.Printf("%s Uninstalling %d application(s):\n\n", cyan("📦"), len(appsToUninstall))

	success := 0
	skipped := 0
	// removed holds the applications this run uninstalled or found absent.
	removed := map[string]bool{}
	for i, target := range targets {
		app := target.app
		fmt.Printf("[%d/%d] %s (%s)\n", i+1, len(appsToUninstall), app.Name, app.InstallMethod)

		if providerTools[strings.ToLower(app.Name)] && !force {
			// An application that used this tool may have failed to uninstall,
			// including a selected one that has no tracking row.
			users, err := providerToolUsers(repo, opts.settings, app, nil)
			if err != nil {
				fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
				failures = append(failures, err)
				continue
			}
			for _, other := range appsToUninstall {
				if !removed[strings.ToLower(other.Name)] && !strings.EqualFold(other.Name, app.Name) &&
					usesTool(other, app) && !containsFoldString(users, other.Name) {
					users = append(users, other.Name)
				}
			}
			if len(users) > 0 {
				err := providerToolHeld(app.Name, users)
				fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
				failures = append(failures, err)
				continue
			}
		}

		if err := cmp.Or(validateExplicitRemoval(app), checkDesktopData(app, removeDockerData)); err != nil {
			fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
			failures = append(failures, err)
			continue
		}
		scriptDownload := providers.Policy(app.InstallMethod).ScriptDownload
		if !target.structured && !target.configures() && target.command == "" {
			fmt.Printf("  %s No uninstall or install command is configured\n", red("❌"))
			failures = append(failures, fmt.Errorf("%s: no uninstall or install command is configured", app.Name))
			continue
		}

		// A script option has no installer: its uninstall_command runs in the
		// CLI's own shell, and like curlpipe it has no installed-state probe.
		script := app.InstallMethod == "script"
		noPlugin := script || target.configures()
		appCtx := installers.WithItemScope(ctx, app.InstallScope)
		var installer types.BaseInstaller
		if !noPlugin {
			installer = getUninstallInstaller(appCtx, app.InstallMethod)
		}
		if installer == nil && !scriptDownload && !noPlugin {
			fmt.Printf("  %s Invalid install method: %s\n", red("❌"), app.InstallMethod)
			failures = append(failures, fmt.Errorf("%s: invalid install method %q", app.Name, app.InstallMethod))
			continue
		}

		// Curlpipe has no reliable installed-state probe. Only a successful
		// explicit uninstall command permits clearing its records and files.
		installed := true
		target.useInstaller(installer)
		var err error
		switch {
		case target.configures():
			// Only DevEx's record shows that its configuration was applied.
			installed, err = agentapi.ProbeInstalled(ctx, repo, app, nil)
		case !scriptDownload && !script:
			installed, err = probeUninstallTarget(&target, installer, out)
		}
		if err != nil {
			fmt.Printf("  %s Failed to check installation status: %v\n", red("❌"), err)
			failures = append(failures, fmt.Errorf("%s: failed to check installation status: %w", app.Name, err))
			continue
		}

		var stopped []string
		if backup && (installed || !keepConfig || !keepData) {
			if stopped, err = backupBeforeRemoval(ctx, target, installed, repo, out); err != nil {
				failures = append(failures, fmt.Errorf("%s: backup failed: %w", app.Name, err))
				continue
			}
		}

		if stopServices && installed {
			if err := stopAppServices(ctx, &app); err != nil {
				fmt.Printf("  %s Warning: Failed to stop services: %s\n", yellow("⚠️"), indentLines(err))
				failures = append(failures, fmt.Errorf("%s: failed to stop services: %w", app.Name, err))
			}
		}

		units, err := stopUserUnits(ctx, app.Name, removed, out)
		if err != nil {
			fmt.Printf("  %s Not removed: %v\n", red("❌"), err)
			failures = append(failures, err)
			if !stopServices {
				failures = append(failures, startUnits(ctx, app.Name, stopped)...)
			}
			continue
		}

		var uninstallResp sdk.Response
		if script {
			err = removeScriptApplication(ctx, opts.settings, target.app)
		} else if !noPlugin && (installed || target.structured || app.HasProviderSources()) {
			uninstallResp, err = target.uninstall(appCtx, installer, repo, keepData)
		}
		var restart bool
		if target.visualStudio() {
			restart, err = installers.StudioChange(uninstallResp, app.Name, err)
		} else {
			restart = installers.AsksForRestart(app.InstallMethod, uninstallResp)
		}
		printUninstallChanges(out, uninstallResp)
		if err != nil {
			var manual *sdk.ManualRemovalRequiredError
			if outcome := tui.ChangeFailure(err); outcome != tui.OutcomeFailed {
				fmt.Fprintln(out, outcome.FailureMessage(app.Name, err))
			} else if errors.As(err, &manual) {
				fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
			} else {
				fmt.Printf("  %s Failed to uninstall: %v\n", red("❌"), err)
			}
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
			if err := restartUserUnits(ctx, app.Name, units); err != nil {
				failures = append(failures, err)
			}
			if !stopServices {
				// The application is still there, so undo the stop for its backup.
				failures = append(failures, startUnits(ctx, app.Name, stopped)...)
			}
			continue
		}
		installed = target.removed(installed, uninstallResp)
		kept := leftInPlace(uninstallResp)
		if kept != "" {
			// It was there before DevEx, which still undoes its own files below.
			fmt.Fprintf(out, "  %s Left in place: %s\n", yellow("⚠️"), terminalText(kept))
			installed = false
		}
		if restart {
			// Also for a Windows feature that is off already, but not finished.
			fmt.Fprintln(out, tui.RestartMessage(app.Name))
			if opts.restartNeeded != nil {
				opts.restartNeeded(app.Name)
			}
		}
		unitErr := undoUserUnits(ctx, app.Name, removed, keepConfig, false, out)
		if !installed && keepConfig && keepData && unitErr == nil {
			switch {
			case kept != "": // said above
			case uninstallResponseRemovedNonPackage(uninstallResp):
				fmt.Fprintf(out, "  %s Package already absent; cleaned up DevEx-owned repository files\n", yellow("⚠️"))
			default:
				fmt.Fprintf(out, "  %s Not installed (skipping)\n", yellow("⚠️"))
			}
			skipped++
			removed[strings.ToLower(app.Name)] = true
			if err := clearUninstallRecords(repo, app.Name); err != nil {
				failures = append(failures, fmt.Errorf("%s: failed to clear stale installation records: %w", app.Name, err))
			}
			continue
		}

		if removeDockerData && !target.configures() && runtime.GOOS == "linux" && strings.EqualFold(app.Name, "docker") {
			if remaining := remainingDockerEngine(ctx); remaining != "" {
				failures = append(failures, fmt.Errorf("%s: Docker data was kept: %s after the uninstall, so another Docker engine (such as docker.io or a manual install) may own /var/lib/docker; remove it, then delete /var/lib/docker yourself, and /var/lib/containerd too if nothing else uses containerd", app.Name, remaining))
			} else if !installed || !target.removedDockerEngine(uninstallResp) {
				fmt.Fprintln(out, "  Docker data was kept because this uninstall did not remove a Docker Engine package. To delete it manually, run sudo rm -rf -- /var/lib/docker and, if nothing else uses containerd, sudo rm -rf -- /var/lib/containerd.")
			} else {
				dirs := []string{"/var/lib/docker"}
				containerd := remainingContainerd(ctx)
				if containerd == "" {
					dirs = append(dirs, "/var/lib/containerd")
				}
				if err := removeDockerDataFiles(ctx, dirs); err != nil {
					failures = append(failures, fmt.Errorf("%s: packages removed but Docker data cleanup failed: %w; retry with sudo rm -rf -- %s", app.Name, err, strings.Join(dirs, " ")))
				}
				if containerd != "" {
					fmt.Fprintf(out, "  %s /var/lib/containerd was kept because %s, so other containers may use it; Docker images may also be stored there; if nothing else uses containerd, remove containerd and then run sudo rm -rf -- /var/lib/containerd\n", yellow("⚠️"), containerd)
				}
			}
		}
		removed[strings.ToLower(app.Name)] = true
		if installed {
			success++
			if !restart {
				fmt.Printf("  %s Successfully uninstalled\n", green("✅"))
			}
		} else {
			skipped++
			switch {
			case kept != "":
				fmt.Fprintln(out, "  Cleaning up what DevEx added")
			case target.configures():
				fmt.Fprintln(out, "  Not installed; retrying requested cleanup")
			default:
				fmt.Fprintln(out, "  Package already absent; retrying requested cleanup")
			}
		}

		cleanupFailed := false
		cleanup := func(what string, err error) {
			if err == nil {
				return
			}
			fmt.Printf("  %s Warning: Failed to clean up %s: %v\n", yellow("⚠️"), what, err)
			cleanupFailed = true
			failures = append(failures, fmt.Errorf("%s: package removed; %s cleanup failed: %w; tracking retained for retry or manual cleanup", app.Name, what, err))
		}
		cleanup("systemd user units", unitErr)
		// cleanup_files may cover the directory that a restored or kept file is in.
		userFiles, userFilesErr := configfiles.UserFiles(app.Name)
		if !keepConfig {
			cleanup("config", cleanupConfig(&app, func(line string) { fmt.Fprintf(out, "  %s\n", line) }))
			cleanup("shell startup", undoShellActions(ctx, repo, opts.settings, app, removed, false, out))
		}

		if !keepData && len(app.CleanupFiles) > 0 {
			if userFilesErr != nil {
				cleanup("data", userFilesErr)
			} else {
				cleanup("data", cleanupDataFiles(&app, userFiles, out))
			}
		}

		if cleanupSystem && installed && !target.configures() {
			if err := cleanupSystemFiles(ctx, &app); err != nil {
				fmt.Printf("  %s Warning: Failed to clean up system files: %s\n", yellow("⚠️"), indentLines(err))
				// Another uninstall skips this step once the package is gone, so
				// keeping the tracking record would not allow a retry.
				failures = append(failures, fmt.Errorf("%s: package removed; system file cleanup failed, finish it manually: %w", app.Name, err))
			} else {
				fmt.Printf("  %s Cleaned up system files\n", green("🧹"))
			}
		}

		if cleanupFailed {
			continue
		}
		if err := clearUninstallRecords(repo, app.Name); err != nil {
			fmt.Printf("  %s Failed to update installation records: %v\n", red("❌"), err)
			failures = append(failures, fmt.Errorf("%s: uninstalled but failed to update installation records: %w", app.Name, err))
		} else if !keepConfig {
			if err := forgetUserFiles(app.Name); err != nil {
				failures = append(failures, fmt.Errorf("%s: uninstalled but failed to remove its records of changed files: %w", app.Name, err))
			}
		}

		fmt.Println()
	}

	if removeOrphans && success > 0 {
		fmt.Printf("\n%s Checking for orphaned packages...\n", cyan("🔍"))
		removeOrphanedPackages(ctx)
	}

	if len(failures) > 0 {
		fmt.Printf("%s Uninstall finished with errors!\n", red("❌"))
	} else {
		fmt.Printf("%s Uninstall complete!\n", green("✅"))
	}
	fmt.Printf("  Successfully uninstalled: %s\n", green(fmt.Sprintf("%d", success)))
	if skipped > 0 {
		fmt.Printf("  Skipped (not installed): %s\n", yellow(fmt.Sprintf("%d", skipped)))
	}
	if len(failures) > 0 {
		fmt.Printf("  Failed: %s\n", red(fmt.Sprintf("%d", len(failures))))
	}

	return uninstallFailuresError(failures)
}

// cleanupDataFiles removes the paths in cleanup_files, except those that hold
// one of the user's own files.
func cleanupDataFiles(app *types.AppConfig, userFiles []string, out io.Writer) error {
	removed := false
	for _, file := range app.CleanupFiles {
		if held := heldUserFile(file, userFiles); held != "" {
			fmt.Fprintf(out, "  Keep data: %s, because it holds your file %s\n", file, held)
			continue
		}
		if err := removeFileIfExists(file); err != nil {
			return fmt.Errorf("failed to remove data file %s: %w", file, err)
		}
		removed = true
	}
	if removed {
		fmt.Fprintln(out, "  🧹 Removed data files")
	}
	return nil
}

// heldUserFile returns the first of userFiles that is path or inside it.
func heldUserFile(path string, userFiles []string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := utils.GetHomeDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(home, rest)
	}
	// Removal follows symlinks in the parent directories, but not path itself.
	resolve := func(path string) string {
		if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			return filepath.Join(parent, filepath.Base(path))
		}
		return path
	}
	path = resolve(path)
	for _, file := range userFiles {
		if rel, err := filepath.Rel(path, resolve(file)); err == nil && filepath.IsLocal(rel) {
			return file
		}
	}
	return ""
}

// previewUserFiles shows what an uninstall of app does to the user's files,
// startup lines and systemd user units. skip is as in removeShellActions.
func previewUserFiles(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig, skip map[string]bool, keepConfig bool, out io.Writer) error {
	err := undoUserUnits(ctx, app.Name, skip, keepConfig, true, out)
	if keepConfig {
		return err
	}
	return errors.Join(err,
		configfiles.Cleanup(app.Name, true, func(line string) { fmt.Fprintf(out, "  %s\n", wouldLine(line)) }),
		undoShellActions(ctx, repo, settings, app, skip, true, out),
	)
}

// undoUserFiles puts back the configuration files app's install replaced, and
// removes its copies, shell startup lines and systemd user units.
func undoUserFiles(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig, out io.Writer) error {
	return errors.Join(
		undoUserUnits(ctx, app.Name, nil, false, false, out),
		configfiles.Cleanup(app.Name, false, func(line string) { fmt.Fprintf(out, "  %s\n", line) }),
		undoShellActions(ctx, repo, settings, app, nil, false, out),
	)
}

// forgetUserFiles removes the records that undoUserFiles needs.
func forgetUserFiles(name string) error {
	return errors.Join(configfiles.Forget(name), shellrc.Forget(name), systemduser.Forget(name))
}

// wouldLine turns a cleanup action into its dry-run form.
func wouldLine(line string) string {
	for verb, would := range map[string]string{
		"Remove ": "Would remove configuration: ", "Restore ": "Would restore configuration: ", "Keep ": "Would keep configuration: ",
	} {
		if rest, ok := strings.CutPrefix(line, verb); ok {
			return would + rest
		}
	}
	return line
}

// shellActions returns the shell_init lines and PATH entries app declares.
func shellActions(app types.AppConfig) shellrc.Actions {
	return shellrc.Declared(slices.Concat(app.PreInstall, app.PostInstall))
}

// installedShellActions returns shellActions and what app's earlier definitions
// added to the startup files.
func installedShellActions(app types.AppConfig) (shellrc.Actions, error) {
	actions := shellActions(app)
	recorded, err := shellrc.Recorded(app.Name)
	actions.Add(recorded)
	return actions, err
}

// undoShellActions is removeShellActions for an uninstall, which also takes out
// the lines that only an earlier definition of app had.
func undoShellActions(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig, skip map[string]bool, dryRun bool, out io.Writer) error {
	actions, err := installedShellActions(app)
	if err != nil {
		return err
	}
	_, err = takeActions(ctx, repo, settings, app.Name, actions, skip, dryRun, out)
	return err
}

// removeShellActions takes app's shell_init lines and PATH entries out of the
// user's shell startup files, except those another installed application needs.
// skip holds the lowercase names of applications this run already removed.
func removeShellActions(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig, skip map[string]bool, dryRun bool, out io.Writer) error {
	_, err := takeShellActions(ctx, repo, settings, app, skip, dryRun, out)
	return err
}

// takeShellActions is removeShellActions that also returns the lines it took
// out, or would in a dry run.
func takeShellActions(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig, skip map[string]bool, dryRun bool, out io.Writer) ([]shellrc.Removed, error) {
	return takeActions(ctx, repo, settings, app.Name, shellActions(app), skip, dryRun, out)
}

// takeActions takes the lines for remove out of the startup files. Lines it
// leaves for another application become that one's to remove.
func takeActions(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, name string, remove shellrc.Actions, skip map[string]bool, dryRun bool, out io.Writer) ([]shellrc.Removed, error) {
	return shellrc.Take(ctx, repo, shellrc.TakeOptions{
		Name:   name,
		Remove: remove,
		Skip:   skip,
		DryRun: dryRun,
		Resolve: func(other string) (shellrc.Actions, error) {
			resolved, err := resolveUninstallApp(repo, settings, other)
			if err != nil {
				return shellrc.Actions{}, err
			}
			return shellActions(resolved), nil
		},
		Redact: state.AuditRedactor(settings.Plugins),
		Emit:   func(line string) { fmt.Fprintln(out, line) },
	})
}

// protectedCleanupPaths are never removed by uninstall cleanup, whatever an app config lists
var protectedCleanupPaths = []string{
	"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/opt", "/proc",
	"/root", "/run", "/sbin", "/srv", "/sys", "/tmp", "/usr", "/var",
	"/Applications", "/Library", "/System", "/Users",
}

func cleanupPath(path, home string) (string, error) {
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	return validateCleanupPath(path, home)
}

func removeFileIfExists(path string) error {
	homeDir, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	path, err = cleanupPath(path, homeDir)
	if err != nil {
		return err
	}

	// Root must not follow the invoking user's symlinks out of their home.
	if user, err := homeowner.InvokingUser(); err != nil {
		return err
	} else if rel, relErr := filepath.Rel(homeDir, path); user != nil && relErr == nil && filepath.IsLocal(rel) {
		root, err := os.OpenRoot(homeDir)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		// os.Root refuses absolute symlinks, even ones that stay in the home.
		home, err := filepath.EvalSymlinks(homeDir)
		if err != nil {
			return err
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		rel, err = filepath.Rel(home, filepath.Join(parent, filepath.Base(path)))
		if err != nil {
			return err
		}
		return root.RemoveAll(rel)
	}

	// Check if file exists before trying to remove
	if _, err := os.Lstat(path); os.IsNotExist(err) { // #nosec G703 -- path checked by validateCleanupPath
		return nil // File doesn't exist, nothing to do
	}

	return os.RemoveAll(path) // #nosec G703 -- path checked by validateCleanupPath
}

// validateCleanupPath rejects paths whose recursive removal would destroy unrelated data:
// relative paths, filesystem and system roots, the home directory and any of its parents.
func validateCleanupPath(path, homeDir string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("refusing to remove an empty path")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("refusing to remove relative path %q: cleanup paths must be absolute or start with ~/", path)
	}

	cleaned := filepath.Clean(path)
	if filepath.Dir(cleaned) == cleaned {
		return "", fmt.Errorf("refusing to remove filesystem root %q", cleaned)
	}
	for _, protected := range protectedCleanupPaths {
		if cleaned == protected {
			return "", fmt.Errorf("refusing to remove protected path %q", cleaned)
		}
	}

	home := filepath.Clean(homeDir)
	if cleaned == home || strings.HasPrefix(home+string(filepath.Separator), cleaned+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to remove %q: it is the home directory or one of its parents", cleaned)
	}

	return cleaned, nil
}

// indentLines keeps the lines of a joined error below the step they belong to.
func indentLines(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", "\n    ")
}

// commandFailure says on one line what failed and what the command printed. It
// does not wrap err: DevEx would exit with that command's own exit code.
func commandFailure(what, output string, err error) error {
	message := what + ": " + err.Error()
	if printed := strings.Join(strings.Fields(output), " "); printed != "" {
		message += ": " + printed
	}
	return errors.New(message)
}

// stopActiveUnits stops app's running units, so that they write their data to
// disk, and returns the ones it stopped.
func stopActiveUnits(ctx context.Context, app *types.AppConfig) ([]string, error) {
	units, err := appUnits(ctx, app)
	if err != nil {
		return nil, err
	}
	var stopped []string
	for _, unit := range units {
		if systemdUnit(ctx, unit)["ActiveState"] != "active" {
			continue
		}
		if err := changeUnits(ctx, []string{unit}, "stop"); err != nil {
			return stopped, err
		}
		stopped = append(stopped, unit)
	}
	return stopped, nil
}

// startUnits starts units again, also when ctx was cancelled.
func startUnits(ctx context.Context, name string, units []string) []error {
	if err := changeUnits(context.WithoutCancel(ctx), units, "start"); err != nil {
		return []error{fmt.Errorf("%s: %w", name, err)}
	}
	return nil
}

// backupBeforeRemoval backs up target and returns the units it stopped for
// that. When anything could not be backed up, it says what was kept.
func backupBeforeRemoval(ctx context.Context, target removalTarget, installed bool, repo types.Repository, out io.Writer) ([]string, error) {
	app := &target.app
	var stopped []string
	var err error
	if installed && len(app.CleanupFiles) > 0 {
		stopped, err = stopActiveUnits(ctx, app)
	}
	if err == nil {
		var entry *BackupEntry
		if entry, err = NewBackupManager(repo).CreateBackup(ctx, target); err == nil {
			fmt.Fprintf(out, "  💾 Created backup at: %s\n", entry.BackupPath)
			return stopped, nil
		}
	}
	err = errors.Join(append([]error{err}, startUnits(ctx, app.Name, stopped)...)...)
	fmt.Fprintf(out, "  ❌ Not uninstalled: the backup failed\n    %s\n", indentLines(err))
	record, _ := configfiles.ReadResult(app.Name)
	configPaths, dataPaths, _ := backupPaths(app, record)
	for _, path := range slices.Concat(configPaths, dataPaths) {
		if _, statErr := backupSourceInfo(path); !missingPath(statErr) {
			fmt.Fprintf(out, "  Kept %s\n", path)
		}
	}
	fmt.Fprintln(out, "  Fix the problem and run again, or leave out --backup to uninstall without a backup.")
	return nil, err
}

// stopAppServices stops app's services and keeps them from starting on boot.
func stopAppServices(ctx context.Context, app *types.AppConfig) error {
	return systemctlAppUnits(ctx, app, "stop", "disable")
}

var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// systemctlAppUnits runs the systemctl verbs on every unit app has on this
// host. Its error names each unit and verb that failed.
func systemctlAppUnits(ctx context.Context, app *types.AppConfig, verbs ...string) error {
	units, err := appUnits(ctx, app)
	return errors.Join(err, changeUnits(ctx, units, verbs...))
}

func changeUnits(ctx context.Context, units []string, verbs ...string) error {
	var failures []error
	systemctl := "sudo systemctl"
	if runningAsRoot() && !checkInPath("sudo") {
		systemctl = "systemctl" // minimal systems and containers have no sudo
	}
	for _, unit := range units {
		for _, verb := range verbs {
			output, err := runCommand(ctx, strings.Join([]string{systemctl, verb, unit}, " "))
			if err != nil {
				failures = append(failures, commandFailure(fmt.Sprintf("could not %s %s", verb, unit), output, err))
				continue
			}
			log.Info("Changed service", "service", unit, "action", verb)
		}
	}
	return errors.Join(failures...)
}

// systemdRuntimeDir exists while systemd is running the host.
var systemdRuntimeDir = "/run/systemd/system"

// appUnits returns the systemd units app has on this host. The names of its
// services are alternatives, so a host usually lacks some of them, and others
// are aliases, which systemctl enable refuses: each unit is returned once,
// under its own name. Windows has none, even with a systemctl on PATH.
func appUnits(ctx context.Context, app *types.AppConfig) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	names := getAppServicesForUninstall(app)
	if len(names) == 0 {
		return nil, nil
	}
	if !checkInPath("systemctl") {
		if _, err := os.Stat(systemdRuntimeDir); err == nil {
			return nil, fmt.Errorf("could not check %s: systemctl is not on PATH", strings.Join(names, ", "))
		}
		return nil, nil // a host without systemd has no units
	}
	var units []string
	var failures []error
	for _, name := range names {
		unit := systemdUnit(ctx, name)
		if unit["LoadState"] == "not-found" {
			continue
		}
		if unit["Id"] != "" {
			name = unit["Id"]
		} else if exists, err := unitFileExists(ctx, name); err != nil {
			failures = append(failures, fmt.Errorf("could not check %s: %w", name, err))
			continue
		} else if !exists {
			continue
		}
		if !slices.Contains(units, name) {
			units = append(units, name)
		}
	}
	return units, errors.Join(failures...)
}

// unitFileExists looks for a unit without a running systemd, as in a container.
func unitFileExists(ctx context.Context, name string) (bool, error) {
	output, err := runCommand(ctx, "systemctl list-unit-files --no-legend --no-pager -- "+name)
	if err == nil {
		return strings.Contains(output, name), nil
	}
	// Recent versions also exit with an error, but print nothing, when nothing matches.
	if strings.TrimSpace(output) == "" && ctx.Err() == nil {
		return false, nil
	}
	return false, commandFailure("systemctl list-unit-files", output, err)
}

// getAppServicesForUninstall returns the list of services associated with an app
func getAppServicesForUninstall(app *types.AppConfig) []string {
	// A container's app has no unit; one with its name is another installation.
	// So is the program that a config option only configures.
	if status.InContainer(app) || app.InstallMethod == types.InstallMethodConfig {
		return nil
	}
	serviceMap := map[string][]string{
		"docker":        {"docker.service", "docker.socket"},
		"mysql":         {"mysql.service", "mysqld.service"},
		"postgresql":    {"postgresql.service"},
		"mongodb":       {"mongod.service"},
		"redis":         {"redis.service", "redis-server.service"},
		"nginx":         {"nginx.service"},
		"apache2":       {"apache2.service", "httpd.service"},
		"jenkins":       {"jenkins.service"},
		"elasticsearch": {"elasticsearch.service"},
	}

	if services, ok := serviceMap[strings.ToLower(app.Name)]; ok {
		return services
	}

	return []string{}
}

// hicolorIcons is the icon theme folder whose cache cleanupSystemFiles refreshes.
var hicolorIcons = "/usr/share/icons/hicolor"

// cleanupSystemFiles removes system files like service files, desktop files,
// icons. Its error names each file that is still there.
func cleanupSystemFiles(ctx context.Context, app *types.AppConfig) error {
	log.Info("Cleaning up system files for app", "app", app.Name)

	var failures []error
	// remove reports whether it removed an existing file. It skips absent ones
	// itself, because removeFileIfExists refuses these Unix paths on Windows.
	remove := func(file string) bool {
		if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if err := removeFileIfExists(file); err != nil {
			failures = append(failures, fmt.Errorf("failed to remove %s: %w", file, err))
			return false
		}
		return true
	}

	// Clean up systemd service files
	servicePaths := []string{
		"/etc/systemd/system/",
		"/usr/lib/systemd/system/",
	}
	// Most distributions link /lib to /usr/lib, which would name a file twice.
	if lib, err := filepath.EvalSymlinks("/lib"); err != nil || lib != "/usr/lib" {
		servicePaths = append(servicePaths, "/lib/systemd/system/")
	}

	for _, path := range servicePaths {
		serviceFile := filepath.Join(path, app.Name+".service")
		remove(serviceFile)
	}

	homeDir, _ := utils.GetHomeDir()

	// Clean up desktop files
	desktopPaths := []string{
		"/usr/share/applications/",
		"/usr/local/share/applications/",
	}
	if homeDir != "" {
		desktopPaths = append(desktopPaths, filepath.Join(homeDir, ".local/share/applications/"))
	}

	for _, path := range desktopPaths {
		desktopFile := filepath.Join(path, app.Name+".desktop")
		remove(desktopFile)
	}

	// Clean up icons
	iconPaths := []string{
		hicolorIcons,
		"/usr/share/pixmaps/",
	}
	if homeDir != "" {
		iconPaths = append(iconPaths, filepath.Join(homeDir, ".local/share/icons/"))
	}

	themeChanged := false
	for _, path := range iconPaths {
		// Try to remove icon files with common extensions
		for _, ext := range []string{".png", ".svg", ".xpm"} {
			iconFile := filepath.Join(path, app.Name+ext)
			if remove(iconFile) && path == hicolorIcons {
				themeChanged = true
			}
		}
	}

	// Update icon cache. Without root this always fails, which only matters if
	// the cache still lists an icon removed above.
	if output, err := runCommand(ctx, "gtk-update-icon-cache -f -t "+hicolorIcons); err != nil {
		if themeChanged && !errors.Is(err, exec.ErrNotFound) {
			failures = append(failures, commandFailure("failed to update the icon cache in "+hicolorIcons, output, err))
		} else {
			log.Warn("Failed to update icon cache", "error", err)
		}
	}

	// Clean up man pages
	manPaths := []string{
		"/usr/share/man/man1/",
		"/usr/local/share/man/man1/",
	}

	for _, path := range manPaths {
		manFile := filepath.Join(path, app.Name+".1")
		remove(manFile)
		// Also try with .gz extension
		manFileGz := filepath.Join(path, app.Name+".1.gz")
		remove(manFileGz)
	}

	return errors.Join(failures...)
}

// runCommand is a helper to run shell commands
func runCommand(ctx context.Context, cmd string) (string, error) {
	// Use exec.CommandContext to run the command
	parts := strings.Fields(cmd)
	if len(parts) == 0 {
		return "", fmt.Errorf("empty command")
	}

	command := exec.CommandContext(ctx, parts[0], parts[1:]...)
	output, err := command.CombinedOutput()
	if err != nil {
		return string(output), err
	}
	return string(output), nil
}

// handleOrphanRemoval attempts to remove orphaned packages based on the detected package manager
func handleOrphanRemoval(ctx context.Context) {
	manager := NewDependencyManager(nil).packageManager
	if manager == "" {
		fmt.Println("No system provider available for orphan removal")
		return
	}
	info, err := installers.ProviderPluginInfo(ctx, manager)
	if err == nil && !info.HasCommand(sdk.CommandAutoremove) {
		err = fmt.Errorf("%s does not support autoremove", manager)
	}
	if err == nil {
		_, err = installers.RunProviderRequest(ctx, manager, sdk.NewRequest(sdk.CommandAutoremove))
	}
	if err != nil {
		fmt.Printf("Could not remove orphaned packages: %v\n", err)
		return
	}
	fmt.Printf("Removed orphaned packages with %s\n", manager)
}

// leftInPlace returns why a plugin removed nothing although the item is there,
// such as a Windows feature that was on before DevEx.
func leftInPlace(resp sdk.Response) string {
	for _, result := range resp.Results {
		if result.Status != sdk.StatusSkipped || result.Error == "" {
			return ""
		}
	}
	if len(resp.Results) == 0 {
		return ""
	}
	return resp.Results[0].Error
}

// desktopData names the data that removing app deletes as well, if any.
func desktopData(app types.AppConfig) string {
	if !isDockerDesktop(app) {
		return ""
	}
	return dockerdesktop.Data()
}

func isDockerDesktop(app types.AppConfig) bool {
	return strings.EqualFold(app.Name, "docker") && (app.InstallMethod == types.InstallMethodVendor || app.InstallMethod == "winget")
}

// checkDesktopData stops an uninstall on Windows that deletes more than the
// application: Docker Desktop's own uninstaller also deletes its data.
func checkDesktopData(app types.AppConfig, agreed bool) error {
	if data := desktopData(app); data != "" && !agreed {
		return fmt.Errorf("the uninstaller of Docker Desktop also deletes its images, containers and volumes (in %s); back up what you need, then add --remove-docker-data", data)
	}
	return nil
}

// dockerEnginePackages own /var/lib/docker. Compose, Buildx and the CLI also
// work with another engine, so removing only those keeps its data.
var dockerEnginePackages = []string{"docker-ce", "docker", "docker.io", "moby-engine"}

// removedDockerEngine reports whether a plugin response says a Docker Engine
// package was removed. package-manager-apt reports every package of an item as
// removed when any one was, so present, when known, must name it too.
func (target removalTarget) removedDockerEngine(resp sdk.Response) bool {
	// npm's or snap's docker package does not own /var/lib/docker.
	policy := providers.Policy(target.app.InstallMethod)
	system := policy.Dependents || policy.Resource != ""
	if target.app.InstallMethod == types.InstallMethodPlugin {
		system = types.InstallPluginName(target.app.InstallMethod, target.command) == "package-manager-docker"
	}
	if !system {
		return false
	}
	for _, result := range resp.Results {
		if result.Status != sdk.StatusRemoved {
			continue
		}
		for _, change := range result.Changes {
			if change.Kind != "package" || change.Action != "removed" {
				continue
			}
			// package-manager-docker names all its packages in one change.
			for _, name := range strings.Fields(change.Name) {
				bare, _, _ := strings.Cut(name, ":") // apt accepts docker-ce:amd64
				if slices.Contains(dockerEnginePackages, bare) && (target.present == nil || target.present[name]) {
					return true
				}
			}
		}
	}
	return false
}

// remainingDockerEngine returns a phrase describing a Docker CLI, daemon,
// systemd unit binary, or listening socket still present after the uninstall.
// Its data in /var/lib/docker must stay: the removal may have left another
// engine, such as docker.io or a manual install, or removed nothing at all
// (an older saved uninstall command removes packages that were never there).
func remainingDockerEngine(ctx context.Context) string {
	for _, binary := range []string{"docker", "dockerd"} {
		if path, err := exec.LookPath(binary); err == nil {
			return path + " is still installed"
		}
	}

	unitRunning := false
	if _, err := exec.LookPath("systemctl"); err == nil {
		out, err := exec.CommandContext(ctx, "systemctl", "show", "--property=ActiveState,ExecStart", "docker.service", "docker.socket").CombinedOutput()
		if err != nil {
			if _, statErr := os.Stat("/run/systemd/system"); statErr == nil {
				return fmt.Sprintf("docker.service could not be checked (%v)", err)
			}
		} else {
			for line := range strings.SplitSeq(string(out), "\n") {
				line = strings.TrimSpace(line)
				if state, ok := strings.CutPrefix(line, "ActiveState="); ok {
					if state != "" && state != "inactive" && state != "failed" {
						unitRunning = true
					}
					continue
				}
				if execPath := systemdExecStartPath(line); execPath != "" {
					// An active unit alone proves nothing: on Arch, a removed
					// engine's daemon keeps running after its binary is gone.
					if _, statErr := os.Stat(execPath); !filepath.IsAbs(execPath) || !errors.Is(statErr, fs.ErrNotExist) {
						return "docker.service still points to " + execPath
					}
				}
			}
		}
	}

	if !unitRunning {
		sock, err := listeningDockerSocket()
		if err != nil {
			return fmt.Sprintf("the Docker socket could not be checked (%v)", err)
		}
		if sock != "" {
			return "a Docker daemon is still listening on " + sock
		}
	}

	return ""
}

func systemdExecStartPath(line string) string {
	val, ok := strings.CutPrefix(line, "ExecStart=")
	if !ok {
		return ""
	}
	_, after, ok := strings.Cut(val, "path=")
	if !ok {
		return ""
	}
	if before, _, found := strings.Cut(after, " ;"); found {
		after = before
	} else if before, _, found := strings.Cut(after, "}"); found {
		after = before
	}
	return strings.TrimSpace(after)
}

func listeningDockerSocket() (string, error) {
	data, err := os.ReadFile(procNetUnixPath)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 8 {
			continue
		}
		if fields[7] != "/run/docker.sock" && fields[7] != "/var/run/docker.sock" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 64)
		if err == nil && flags&0x10000 != 0 {
			return fields[7], nil
		}
	}
	return "", nil
}

// remainingContainerd says how containerd is still present after the uninstall,
// or returns "" if it is gone. Its data in /var/lib/containerd must stay while
// another runtime (such as nerdctl) may use it. Arch, for one, keeps the
// containerd package when Docker is removed.
func remainingContainerd(ctx context.Context) string {
	if path, err := exec.LookPath("containerd"); err == nil {
		return path + " is still installed"
	}
	if exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "containerd.service").Run() == nil {
		return "containerd.service is still running"
	}
	return ""
}

// cleanupDockerData runs only after explicit opt-in, successful package
// removal and no remaining Docker engine detected.
func cleanupDockerData(ctx context.Context, dirs []string) error {
	_, err := utils.ExecInstallHookWithContext(ctx, types.InstallCommand{Scope: "system", Shell: `set -eu
if [ -d /run/systemd/system ]; then
  for unit in docker.service docker.socket; do
    if systemctl is-active --quiet "$unit"; then
      systemctl stop "$unit"
    fi
  done
fi
rm -rf -- ` + strings.Join(dirs, " ")})
	return err
}

// providerToolUsers returns the tracked applications, other than the ones in
// skip, that use tool, as usesTool tells. Tracking rows hold only names, so
// each app's provider comes from its saved definition or the catalog.
func providerToolUsers(repo types.Repository, settings config.CrossPlatformSettings, tool types.AppConfig, skip map[string]bool) ([]string, error) {
	installed, err := repo.ListApps()
	if err != nil {
		return nil, fmt.Errorf("cannot check which applications still use %s: %w", tool.Name, err)
	}
	var users []string
	for _, tracked := range installed {
		if strings.EqualFold(tracked.Name, tool.Name) || skip[strings.ToLower(tracked.Name)] {
			continue
		}
		user := tracked
		if resolved, err := resolveUninstallApp(repo, settings, tracked.Name); err == nil {
			user = resolved
		} else if receipt, ok := inventory.ReadReceipt(repo, tracked.Name); ok {
			user.InstallMethod = receipt.Manager
		}
		if usesTool(user, tool) {
			users = append(users, tracked.Name)
		}
	}
	return users, nil
}

// usesTool reports whether app needs tool: app installs through a provider that
// requires it (Node.js through mise needs mise), or both install through the
// same provider and app shares a runtime that tool owns (Aider needs uv).
func usesTool(app, tool types.AppConfig) bool {
	if tool.ThirdPartyRepository != nil && containsFoldString(app.Dependencies, tool.Name) {
		return true
	}
	if containsFoldString(providerToolRequirements(app.InstallMethod), tool.Name) {
		return true
	}
	if !strings.EqualFold(app.InstallMethod, tool.InstallMethod) {
		return false
	}
	owned := types.ToolNames(tool.ProviderConfig, false)
	return slices.ContainsFunc(types.ToolNames(app.ProviderConfig, true), func(runtime string) bool {
		return containsFoldString(owned, runtime)
	})
}

// providerToolRequirements returns the tools a provider needs installed. A
// provider no plugin manifest describes has unknown requirements, not none,
// so it is taken to need the tool of its own name (mise, docker): uninstall
// keeps that tool, and removes it last, while apps still use the provider.
func providerToolRequirements(method string) []string {
	if _, ok := providers.Lookup(method); ok || strings.TrimSpace(method) == "" {
		return types.ProviderRequirements(method)
	}
	return []string{method}
}

func containsFoldString(values []string, value string) bool {
	for _, existing := range values {
		if strings.EqualFold(existing, value) {
			return true
		}
	}
	return false
}

// holdProviderTools keeps a provider's own tool (mise, Docker) or a shared
// runtime (uv, Node.js) installed while tracked applications outside this run
// still use it, and orders the tools it removes after the applications in the
// same run that use them. It returns the names of those tools, which are
// checked again right before removal in case a user's removal failed.
// --force removes a tool anyway.
func holdProviderTools(repo types.Repository, settings config.CrossPlatformSettings, apps []types.AppConfig, force bool) ([]types.AppConfig, map[string]bool, []error) {
	tools := map[string]bool{}
	if repo == nil || len(apps) == 0 {
		return apps, tools, nil
	}
	removing := make(map[string]bool, len(apps))
	for _, app := range apps {
		removing[strings.ToLower(app.Name)] = true
	}
	var kept, last []types.AppConfig
	var held []error
	for _, app := range apps {
		users, err := providerToolUsers(repo, settings, app, removing)
		if err != nil && !force {
			held = append(held, err)
			continue
		}
		usedInRun := false
		for _, other := range apps {
			usedInRun = usedInRun || (!strings.EqualFold(other.Name, app.Name) && usesTool(other, app))
		}
		switch {
		case len(users) > 0 && !force:
			held = append(held, providerToolHeld(app.Name, users))
		case len(users) > 0 || usedInRun:
			tools[strings.ToLower(app.Name)] = true
			last = append(last, app)
		default:
			kept = append(kept, app)
		}
	}
	return append(kept, usersFirst(last)...), tools, held
}

// usersFirst orders tools so that one that uses another comes before it:
// Node.js, which installs through mise, before mise.
func usersFirst(tools []types.AppConfig) []types.AppConfig {
	ordered := make([]types.AppConfig, 0, len(tools))
	placed := make([]bool, len(tools))
	var place func(i int)
	place = func(i int) {
		if placed[i] {
			return
		}
		placed[i] = true
		for j, other := range tools {
			if usesTool(other, tools[i]) {
				place(j)
			}
		}
		ordered = append(ordered, tools[i])
	}
	for i := range tools {
		place(i)
	}
	return ordered
}

func providerToolHeld(tool string, users []string) error {
	return fmt.Errorf("%s is still used to install %s; uninstall them first or in the same command, or pass --force", tool, strings.Join(users, ", "))
}
