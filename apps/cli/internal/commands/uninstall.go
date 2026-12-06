package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/fatih/color"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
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
  • Cleaning up configuration files (optional)
  • Removing dependencies that are no longer needed (optional)
  • Updating the local installation database

Safety features:
  • Confirmation prompts for destructive operations
  • Options to preserve configuration and data`,
		Example: `  # Uninstall a specific application
  devex uninstall --app curl

  # Preview clearing a stale record without running a package manager
  devex uninstall --forget curl --dry-run

  # Clear the record and saved definition only
  devex uninstall --forget curl

  # Uninstall multiple applications
  devex uninstall --apps "git,docker,node"

  # Uninstall by category
  devex uninstall --category "Development Tools"

  # Force uninstall without confirmation
  devex uninstall --app mysql --force

  # Uninstall but keep configuration files
  devex uninstall --app vscode --keep-config

  # Uninstall Docker and permanently delete its Linux images, containers and volumes
  devex uninstall --app Docker --remove-docker-data`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if name := viper.GetString("forget"); name != "" || cmd.Flags().Changed("forget") {
				for _, flag := range []string{"app", "apps", "category", "all", "keep-config", "keep-data", "remove-docker-data", "remove-orphans", "cascade", "backup", "stop-services", "cleanup-system"} {
					if cmd.Flags().Changed(flag) {
						return fmt.Errorf("--forget cannot be combined with --%s", flag)
					}
				}
				return forgetUninstallRecord(cmd, repo, name, viper.GetBool("force"))
			}
			if removeDockerData && keepData {
				return fmt.Errorf("--remove-docker-data cannot be combined with --keep-data")
			}
			// Determine which flag was used
			if appName != "" {
				apps = []string{appName}
			}

			return runUninstall(cmd.Context(), apps, category, all, force, keepConfig, keepData, removeOrphans, cascade, backup, stopServices, cleanupSystem, removeDockerData, repo, settings, cmd.OutOrStdout(), cmd.ErrOrStderr())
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
	cmd.Flags().BoolVar(&keepConfig, "keep-config", false, "Keep configuration files")
	cmd.Flags().BoolVar(&removeDockerData, "remove-docker-data", false, "Permanently delete /var/lib/docker and /var/lib/containerd after uninstalling Docker on Linux (data is kept by default)")
	cmd.Flags().BoolVar(&keepData, "keep-data", false, "Keep user data and databases")
	cmd.Flags().BoolVar(&removeOrphans, "remove-orphans", false, "Remove orphaned dependencies")
	cmd.Flags().BoolVar(&cascade, "cascade", false, "Allow noncritical dependency conflicts (select dependents explicitly)")
	cmd.Flags().BoolVar(&backup, "backup", false, "Create backup before uninstalling")
	cmd.Flags().BoolVar(&stopServices, "stop-services", false, "Stop services before uninstalling")
	cmd.Flags().BoolVar(&cleanupSystem, "cleanup-system", false, "Clean up system files (service files, desktop files, icons)")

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
	readAptManagedFile     = os.ReadFile
	statAptManagedFile     = os.Stat
	readAptSourcesDir      = os.ReadDir
	removeAptManagedFile   = removePrivilegedAptFile
)

// missingPackagesReporter is implemented by installers that can name which of
// an app's packages are absent and drop them from a removal command.
type missingPackagesReporter interface {
	MissingPackages(command string) ([]string, error)
	WithoutPackages(command, probe string, absent []string) (string, error)
}

// probeUninstallTarget reports whether any of app's packages is installed.
// When only some are missing, it narrows app's removal command to the packages
// still present, so a partial install is still removed rather than skipped
// and forgotten.
func probeUninstallTarget(app *types.AppConfig, installer types.BaseInstaller, out io.Writer) (bool, error) {
	reporter, ok := installer.(missingPackagesReporter)
	if !ok {
		return installer.IsInstalled(app.PackageQueryCommand())
	}
	probe := app.PackageQueryCommand()
	missing, err := reporter.MissingPackages(probe)
	if err != nil || len(missing) == 0 {
		return err == nil, err
	}
	removal := packageRemovalCommand(*app)
	remaining, err := reporter.WithoutPackages(removal, probe, missing)
	if err != nil {
		return false, fmt.Errorf("cannot leave out the absent packages %s: %w", strings.Join(missing, ", "), err)
	}
	if remaining == "" {
		return false, nil
	}
	if remaining != removal {
		fmt.Fprintf(out, "  Already absent: %s; removing the remaining packages\n", strings.Join(missing, ", "))
		app.UninstallCommand = remaining
	}
	return true, nil
}

func resolveUninstallApp(repo types.Repository, settings config.CrossPlatformSettings, name string) (types.AppConfig, error) {
	receipt, hasReceipt := inventory.ReadReceipt(repo, name)

	data, definitionErr := repo.Get("installed-app-definition:" + normalizeInstallLookup(name))
	if definitionErr != nil && !strings.Contains(definitionErr.Error(), "not found") {
		return types.AppConfig{}, fmt.Errorf("failed to read installed definition for %s: %w", name, definitionErr)
	}
	if definitionErr == nil && data != "" {
		var definition types.CrossPlatformApp
		if err := json.Unmarshal([]byte(data), &definition); err != nil {
			return types.AppConfig{}, fmt.Errorf("invalid installed definition for %s: %w", name, err)
		}
		if definition.Name == "" {
			return types.AppConfig{}, fmt.Errorf("invalid installed definition for %s: application name is empty", name)
		}
		// Treat a pre-v2 saved definition (which decodes with zero install
		// options) as absent so uninstall falls through to receipt/catalog/manual
		// removal instead of returning an empty installer.
		if len(definition.Install) > 0 {
			if !hasReceipt {
				receipt, hasReceipt = inventory.ReadReceipt(repo, definition.Name)
			}
			if !hasReceipt {
				return definition.ToLegacyAppConfig(), nil
			}
			if matched, ok := matchCrossPlatformAppToReceipt(definition, receipt); ok {
				return matched.ToLegacyAppConfig(), nil
			}
		}
	}

	installedApp, installedErr := repo.GetApp(name)
	if installedErr != nil && !strings.Contains(installedErr.Error(), "not found") {
		return types.AppConfig{}, fmt.Errorf("failed to read installation record for %s: %w", name, installedErr)
	}
	if installedApp != nil && !hasReceipt {
		receipt, hasReceipt = inventory.ReadReceipt(repo, installedApp.Name)
	}
	if installedApp != nil && installedApp.InstallMethod != "" {
		if !hasReceipt || appConfigMatchesReceipt(*installedApp, receipt) {
			return *installedApp, nil
		}
	}

	// Look up the full CrossPlatformApp in the catalog so recorded receipts
	// (including legacy manager-only receipts) win over channel preferences.
	normalized := normalizeInstallLookup(name)
	for _, entry := range settings.GetAllApps() {
		if normalizeInstallLookup(entry.Name) == normalized || normalizeInstallLookup(entry.SelectedOption().InstallCommand()) == normalized {
			entryReceipt, hasEntryReceipt := receipt, hasReceipt
			if !hasEntryReceipt {
				entryReceipt, hasEntryReceipt = inventory.ReadReceipt(repo, entry.Name)
			}
			if hasEntryReceipt {
				recLabel := channels.InferRecordedChannel(entryReceipt, entry)
				if recLabel == "" && entryReceipt.Manager != "" && entryReceipt.Manager != "unknown" {
					recLabel = strings.TrimSpace(entryReceipt.Manager)
				}
				if recLabel != "" {
					switched, _, err := channels.Resolve(entry, channels.Preferences{}, recLabel)
					if err != nil {
						return types.AppConfig{}, fmt.Errorf("cannot uninstall %s: recorded channel %q is no longer offered in the catalog and no matching saved definition is available; remove it manually and run 'devex uninstall --forget %q' to clear the record", entry.Name, recLabel, entry.Name)
					}
					return switched.ToLegacyAppConfig(), nil
				}
			}
			if chosen, _, err := channels.Resolve(entry, channels.PreferencesFromViper(), ""); err == nil {
				return chosen.ToLegacyAppConfig(), nil
			}
			return entry.ToLegacyAppConfig(), nil
		}
	}

	if hasReceipt {
		recLabel := strings.TrimSpace(receipt.Channel)
		if recLabel == "" && receipt.Manager != "" && receipt.Manager != "unknown" {
			recLabel = strings.TrimSpace(receipt.Manager)
		}
		if recLabel != "" {
			return types.AppConfig{}, fmt.Errorf("cannot uninstall %s: recorded channel %q is no longer offered in the catalog and no matching saved definition is available; remove it manually and run 'devex uninstall --forget %q' to clear the record", name, recLabel, name)
		}
	}

	catalogApp, catalogErr := settings.GetApplicationByName(name)
	if catalogErr == nil && catalogApp != nil {
		return *catalogApp, nil
	}

	if installedApp != nil {
		return types.AppConfig{}, fmt.Errorf("application %q is tracked but its installed definition is unavailable", name)
	}
	return types.AppConfig{}, fmt.Errorf("application %q is not tracked by DevEx and was not found in configuration", name)
}

// canonicalUninstallName maps a kebab-case name such as claude-code to the
// application it names: a tracked application first, then the catalog.
func canonicalUninstallName(repo types.Repository, settings config.CrossPlatformSettings, name string) (string, error) {
	// A saved definition under the exact name wins, so a retry after a
	// partial uninstall keeps acting on the record it started with.
	data, err := repo.Get("installed-app-definition:" + normalizeInstallLookup(name))
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return "", fmt.Errorf("failed to read installed definition for %s: %w", name, err)
	}
	if err == nil && data != "" {
		return name, nil
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return "", fmt.Errorf("failed to list installed applications: %w", err)
	}
	for _, app := range tracked {
		if strings.EqualFold(app.Name, name) {
			return app.Name, nil
		}
	}
	for _, app := range settings.GetAllApps() {
		if strings.EqualFold(strings.TrimSpace(app.Name), name) {
			return app.Name, nil
		}
	}
	if slug := types.AppSlug(name); slug != "" {
		for _, app := range tracked {
			if types.AppSlug(app.Name) == slug {
				return app.Name, nil
			}
		}
	}
	return settings.CanonicalAppName(name), nil
}

func clearUninstallRecords(repo types.Repository, name string) error {
	if err := repo.DeleteApp(name); err != nil {
		return fmt.Errorf("failed to remove installation record: %w", err)
	}
	if err := repo.Set("installed-app-definition:"+normalizeInstallLookup(name), ""); err != nil {
		return fmt.Errorf("failed to clear saved application definition: %w", err)
	}
	if err := repo.Set(inventory.ReceiptKey(name), ""); err != nil {
		return fmt.Errorf("failed to clear install receipt: %w", err)
	}
	if err := tui.ClearLifecycle(repo, name); err != nil {
		return fmt.Errorf("failed to clear install state: %w", err)
	}
	return nil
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
			fmt.Print("\nAre you sure you want to continue? (y/N): ")
			var response string
			_, _ = fmt.Scanln(&response)
			if strings.ToLower(response) != "y" {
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
		for _, appName := range apps {
			for _, name := range strings.Split(appName, ",") {
				name, err := canonicalUninstallName(repo, settings, strings.TrimSpace(name))
				if err != nil {
					fmt.Printf("%s %v\n", yellow("⚠️"), err)
					failures = append(failures, err)
					continue
				}
				app, err := resolveUninstallApp(repo, settings, name)
				if err != nil {
					fmt.Printf("%s %v\n", yellow("⚠️"), err)
					failures = append(failures, err)
					continue
				}
				appsToUninstall = append(appsToUninstall, app)
			}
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
	category                                                    string
	dryRun, force, keepConfig, keepData, removeOrphans, cascade bool
	backup, stopServices, cleanupSystem, removeDockerData       bool
	settings                                                    config.CrossPlatformSettings
	// cleanupConfig removes an application's managed configuration files;
	// cleanupConfigFiles when nil.
	cleanupConfig func(*types.AppConfig) error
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
		cleanupConfig = cleanupConfigFiles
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
		if runtime.GOOS != "linux" {
			fmt.Fprintln(warnings, "Warning: --remove-docker-data has no effect outside Linux; remove Docker Desktop data manually.")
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

	fmt.Printf("%s Checking for conflicts...\n", cyan("🔍"))
	conflictDetector := NewConflictDetector(repo)
	conflicts, err := conflictDetector.DetectConflicts(ctx, appsToUninstall, cascade)
	if err != nil {
		log.Warn("Failed to detect conflicts", "error", err)
	} else if len(conflicts) > 0 {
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
		for _, app := range appsToUninstall {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := validateCurlpipeRemoval(app); err != nil {
				fmt.Fprintf(out, "Would not remove %s: %v\n", app.Name, err)
				failures = append(failures, err)
				continue
			}
			command := strings.TrimSpace(app.WithKindSelector(app.UninstallCommand))
			if command == "" {
				command = strings.TrimSpace(app.PackageQueryCommand())
			}
			if command == "" || app.InstallMethod == "" {
				failures = append(failures, fmt.Errorf("%s: cannot preview uninstall without an install method and uninstall or install command", app.Name))
				continue
			}
			fmt.Fprintf(out, "Would uninstall %s via %s: %s\n", app.Name, app.InstallMethod, command)
			if backup {
				fmt.Fprintf(out, "  Would create a backup of %s\n", app.Name)
			}
			if stopServices {
				fmt.Fprintf(out, "  Would stop and disable services: %s\n", strings.Join(getAppServicesForUninstall(&app), ", "))
			}
			if !keepConfig {
				for _, file := range app.ConfigFiles {
					fmt.Fprintf(out, "  Would remove configuration: %s\n", file.Destination)
				}
			}
			if !keepData {
				for _, file := range app.CleanupFiles {
					fmt.Fprintf(out, "  Would remove data: %s\n", file)
				}
			}
			if cleanupSystem {
				fmt.Fprintf(out, "  Would clean system files and refresh icon cache for %s\n", app.Name)
			}
			if removeDockerData && runtime.GOOS == "linux" && strings.EqualFold(app.Name, "docker") {
				fmt.Fprintf(out, "  Would permanently delete Docker data in /var/lib/docker and /var/lib/containerd\n")
			}
			for _, source := range app.AptSources {
				appOwner := tui.NormalizeAptOwner(app.Name)
				if source.SourceName != "" {
					if owner, ok := tui.AptManagedFileOwner(repo, source.SourceName); ok && owner == appOwner {
						fmt.Fprintf(out, "  Would remove APT source %s (if unchanged)\n", source.SourceName)
					}
				}
				if source.KeyName != "" {
					if owner, ok := tui.AptManagedFileOwner(repo, source.KeyName); ok && owner == appOwner {
						fmt.Fprintf(out, "  Would remove APT keyring %s (if unused by other installed apps)\n", source.KeyName)
					}
				}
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
	for i, app := range appsToUninstall {
		fmt.Printf("[%d/%d] %s (%s)\n", i+1, len(appsToUninstall), app.Name, app.InstallMethod)

		if err := validateCurlpipeRemoval(app); err != nil {
			fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
			failures = append(failures, err)
			continue
		}
		if app.InstallMethod != "curlpipe" && strings.TrimSpace(app.UninstallCommand) == "" && strings.TrimSpace(app.PackageQueryCommand()) == "" {
			fmt.Printf("  %s No uninstall or install command is configured\n", red("❌"))
			failures = append(failures, fmt.Errorf("%s: no uninstall or install command is configured", app.Name))
			continue
		}

		installer := getUninstallInstaller(ctx, app.InstallMethod)
		if installer == nil && app.InstallMethod != "curlpipe" {
			fmt.Printf("  %s Invalid install method: %s\n", red("❌"), app.InstallMethod)
			failures = append(failures, fmt.Errorf("%s: invalid install method %q", app.Name, app.InstallMethod))
			continue
		}

		// Curlpipe has no reliable installed-state probe. Only a successful
		// explicit uninstall command permits clearing its records and files.
		installed := true
		var err error
		if app.InstallMethod != "curlpipe" {
			installed, err = probeUninstallTarget(&app, installer, out)
		}
		if err != nil {
			fmt.Printf("  %s Failed to check installation status: %v\n", red("❌"), err)
			failures = append(failures, fmt.Errorf("%s: failed to check installation status: %w", app.Name, err))
			continue
		}

		if !installed && keepConfig && keepData && len(app.AptSources) == 0 {
			fmt.Printf("  %s Not installed (skipping)\n", yellow("⚠️"))
			skipped++
			if err := clearUninstallRecords(repo, app.Name); err != nil {
				failures = append(failures, fmt.Errorf("%s: failed to clear stale installation records: %w", app.Name, err))
			}
			continue
		}

		if backup && installed {
			bm := NewBackupManager(repo)
			backupEntry, err := bm.CreateBackup(ctx, &app)
			if err != nil {
				fmt.Printf("  %s Warning: Failed to create backup: %v\n", yellow("⚠️"), err)
			} else {
				fmt.Printf("  %s Created backup at: %s\n", green("💾"), backupEntry.BackupPath)
			}
		}

		if stopServices && installed {
			if err := stopAppServices(ctx, &app); err != nil {
				fmt.Printf("  %s Warning: Failed to stop services: %v\n", yellow("⚠️"), err)
			}
		}

		if err := func() error {
			if !installed {
				return nil
			}
			return uninstallConfiguredApplication(ctx, app, installer, repo, keepData)
		}(); err != nil {
			var manual *sdk.ManualRemovalRequiredError
			if errors.As(err, &manual) {
				fmt.Printf("  %s Not removed: %v\n", yellow("⚠️"), err)
			} else {
				fmt.Printf("  %s Failed to uninstall: %v\n", red("❌"), err)
			}
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
			continue
		}

		if installed && removeDockerData && runtime.GOOS == "linux" && strings.EqualFold(app.Name, "docker") {
			if remaining := remainingDockerEngine(); remaining != "" {
				failures = append(failures, fmt.Errorf("%s: Docker data was kept: %s is still installed after the uninstall, so another Docker engine (such as docker.io) may own /var/lib/docker; remove it, then delete /var/lib/docker and /var/lib/containerd yourself", app.Name, remaining))
			} else if err := removeDockerDataFiles(ctx); err != nil {
				failures = append(failures, fmt.Errorf("%s: packages removed but Docker data cleanup failed: %w; retry with sudo rm -rf -- /var/lib/docker /var/lib/containerd", app.Name, err))
			}
		}
		if installed {
			success++
			fmt.Printf("  %s Successfully uninstalled\n", green("✅"))
		} else {
			skipped++
			fmt.Fprintln(out, "  Package already absent; retrying requested cleanup")
		}

		cleanupFailed := false
		if !keepConfig {
			if err := cleanupConfig(&app); err != nil {
				fmt.Printf("  %s Warning: Failed to clean up config files: %v\n", yellow("⚠️"), err)
				cleanupFailed = true
				failures = append(failures, fmt.Errorf("%s: package removed; config cleanup failed: %w; tracking retained for retry or manual cleanup", app.Name, err))
			} else if len(app.ConfigFiles) > 0 {
				fmt.Printf("  %s Removed configuration files\n", green("🧹"))
			}
		}

		if !keepData {
			if err := cleanupDataFiles(&app); err != nil {
				fmt.Printf("  %s Warning: Failed to clean up data files: %v\n", yellow("⚠️"), err)
				cleanupFailed = true
				failures = append(failures, fmt.Errorf("%s: package removed; data cleanup failed: %w; tracking retained for retry or manual cleanup", app.Name, err))
			} else if len(app.CleanupFiles) > 0 {
				fmt.Printf("  %s Removed data files\n", green("🧹"))
			}
		}

		if cleanupSystem && installed {
			if err := cleanupSystemFiles(ctx, &app); err != nil {
				fmt.Printf("  %s Warning: Failed to clean up system files: %v\n", yellow("⚠️"), err)
			} else {
				fmt.Printf("  %s Cleaned up system files\n", green("🧹"))
			}
		}

		if len(app.AptSources) > 0 {
			if err := cleanupAptSources(ctx, &app, repo, opts.settings, out, warnings); err != nil {
				fmt.Fprintf(warnings, "  %s Warning: Failed to clean up APT sources: %v\n", yellow("⚠️"), err)
				cleanupFailed = true
				failures = append(failures, fmt.Errorf("%s: package removed; APT source cleanup failed: %w; tracking retained for retry or manual cleanup", app.Name, err))
			}
		}

		if cleanupFailed {
			continue
		}
		if err := clearUninstallRecords(repo, app.Name); err != nil {
			fmt.Printf("  %s Failed to update installation records: %v\n", red("❌"), err)
			failures = append(failures, fmt.Errorf("%s: uninstalled but failed to update installation records: %w", app.Name, err))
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

func cleanupConfigFiles(app *types.AppConfig) error {
	return configfiles.Cleanup(app.Name)
}

func cleanupDataFiles(app *types.AppConfig) error {
	// Clean up data files listed in the cleanup_files section
	for _, file := range app.CleanupFiles {
		if err := removeFileIfExists(file); err != nil {
			return fmt.Errorf("failed to remove data file %s: %w", file, err)
		}
	}
	return nil
}

// protectedCleanupPaths are never removed by uninstall cleanup, whatever an app config lists
var protectedCleanupPaths = []string{
	"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/opt", "/proc",
	"/root", "/run", "/sbin", "/srv", "/sys", "/tmp", "/usr", "/var",
	"/Applications", "/Library", "/System", "/Users",
}

func removeFileIfExists(path string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	// Expand home directory if needed
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(homeDir, path[2:])
	}

	path, err = validateCleanupPath(path, homeDir)
	if err != nil {
		return err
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

// stopAppServices stops services associated with an application
func stopAppServices(ctx context.Context, app *types.AppConfig) error {
	services := getAppServicesForUninstall(app)
	if len(services) == 0 {
		return nil
	}

	log.Info("Stopping services for app", "app", app.Name, "services", services)

	for _, service := range services {
		// Stop the service
		cmd := fmt.Sprintf("sudo systemctl stop %s", service)
		if output, err := runCommand(ctx, cmd); err != nil {
			log.Warn("Failed to stop service", "service", service, "error", err, "output", output)
			// Continue with other services
		} else {
			log.Info("Stopped service", "service", service)
		}

		// Disable the service to prevent it from starting on boot
		cmd = fmt.Sprintf("sudo systemctl disable %s", service)
		if output, err := runCommand(ctx, cmd); err != nil {
			log.Warn("Failed to disable service", "service", service, "error", err, "output", output)
		}
	}

	return nil
}

// getAppServicesForUninstall returns the list of services associated with an app
func getAppServicesForUninstall(app *types.AppConfig) []string {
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

// cleanupSystemFiles removes system files like service files, desktop files, icons
func cleanupSystemFiles(ctx context.Context, app *types.AppConfig) error {
	log.Info("Cleaning up system files for app", "app", app.Name)

	// Clean up systemd service files
	servicePaths := []string{
		"/etc/systemd/system/",
		"/usr/lib/systemd/system/",
		"/lib/systemd/system/",
	}

	for _, path := range servicePaths {
		serviceFile := filepath.Join(path, app.Name+".service")
		if err := removeFileIfExists(serviceFile); err != nil {
			log.Warn("Failed to remove service file", "file", serviceFile, "error", err)
		}
	}

	// Clean up desktop files
	desktopPaths := []string{
		"/usr/share/applications/",
		"/usr/local/share/applications/",
		filepath.Join(os.Getenv("HOME"), ".local/share/applications/"),
	}

	for _, path := range desktopPaths {
		desktopFile := filepath.Join(path, app.Name+".desktop")
		if err := removeFileIfExists(desktopFile); err != nil {
			log.Warn("Failed to remove desktop file", "file", desktopFile, "error", err)
		}
	}

	// Clean up icons
	iconPaths := []string{
		"/usr/share/icons/hicolor/",
		"/usr/share/pixmaps/",
		filepath.Join(os.Getenv("HOME"), ".local/share/icons/"),
	}

	for _, path := range iconPaths {
		// Try to remove icon files with common extensions
		for _, ext := range []string{".png", ".svg", ".xpm"} {
			iconFile := filepath.Join(path, app.Name+ext)
			if err := removeFileIfExists(iconFile); err != nil {
				log.Warn("Failed to remove icon file", "file", iconFile, "error", err)
			}
		}
	}

	// Update icon cache
	cmd := "gtk-update-icon-cache -f -t /usr/share/icons/hicolor"
	if _, err := runCommand(ctx, cmd); err != nil {
		log.Warn("Failed to update icon cache", "error", err)
	}

	// Clean up man pages
	manPaths := []string{
		"/usr/share/man/man1/",
		"/usr/local/share/man/man1/",
	}

	for _, path := range manPaths {
		manFile := filepath.Join(path, app.Name+".1")
		if err := removeFileIfExists(manFile); err != nil {
			log.Warn("Failed to remove man page", "file", manFile, "error", err)
		}
		// Also try with .gz extension
		manFileGz := filepath.Join(path, app.Name+".1.gz")
		if err := removeFileIfExists(manFileGz); err != nil {
			log.Warn("Failed to remove man page", "file", manFileGz, "error", err)
		}
	}

	return nil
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
	// Try different package managers to remove orphans

	// Try APT (Debian/Ubuntu)
	if _, err := exec.LookPath("apt"); err == nil {
		fmt.Println("Removing orphaned packages with APT...")
		if output, err := runCommand(ctx, "sudo apt autoremove -y"); err != nil {
			log.Warn("Failed to remove orphans with APT", "error", err, "output", output)
		} else {
			fmt.Println("✅ Removed orphaned APT packages")
		}
		return
	}

	// Try DNF (Fedora/RHEL)
	if _, err := exec.LookPath("dnf"); err == nil {
		fmt.Println("Removing orphaned packages with DNF...")
		if output, err := runCommand(ctx, "sudo dnf autoremove -y"); err != nil {
			log.Warn("Failed to remove orphans with DNF", "error", err, "output", output)
		} else {
			fmt.Println("✅ Removed orphaned DNF packages")
		}
		return
	}

	// Try Pacman (Arch)
	if _, err := exec.LookPath("pacman"); err == nil {
		fmt.Println("Checking for orphaned packages with Pacman...")
		// First get orphans
		output, err := runCommand(ctx, "pacman -Qtdq")
		if err != nil || strings.TrimSpace(output) == "" {
			fmt.Println("No orphaned packages found")
			return
		}

		// Remove orphans
		orphans := strings.Fields(output)
		fmt.Printf("Found %d orphaned packages, removing...\n", len(orphans))
		cmd := fmt.Sprintf("sudo pacman -Rs --noconfirm %s", strings.Join(orphans, " "))
		if output, err := runCommand(ctx, cmd); err != nil {
			log.Warn("Failed to remove orphans with Pacman", "error", err, "output", output)
		} else {
			fmt.Println("✅ Removed orphaned Pacman packages")
		}
		return
	}

	// Try Zypper (openSUSE)
	if _, err := exec.LookPath("zypper"); err == nil {
		fmt.Println("Removing orphaned packages with Zypper...")
		if output, err := runCommand(ctx, "sudo zypper remove --clean-deps -y"); err != nil {
			log.Warn("Failed to remove orphans with Zypper", "error", err, "output", output)
		} else {
			fmt.Println("✅ Removed orphaned Zypper packages")
		}
		return
	}

	fmt.Println("Could not detect package manager for orphan removal")
}

// remainingDockerEngine returns the path of a Docker CLI or daemon still on
// PATH after the uninstall. Its data in /var/lib/docker must stay: the removal
// may have left another engine, such as docker.io, or removed nothing at all
// (an older saved uninstall command removes packages that were never there).
func remainingDockerEngine() string {
	for _, binary := range []string{"docker", "dockerd"} {
		if path, err := exec.LookPath(binary); err == nil {
			return path
		}
	}
	return ""
}

// cleanupDockerData runs only after explicit opt-in, successful package
// removal and no Docker engine left on PATH.
func cleanupDockerData(ctx context.Context) error {
	_, err := utils.ExecInstallHookWithContext(ctx, types.InstallCommand{Scope: "system", Shell: `set -eu
if [ -d /run/systemd/system ]; then
  for unit in docker.service docker.socket; do
    if systemctl is-active --quiet "$unit"; then
      systemctl stop "$unit"
    fi
  done
fi
rm -rf -- /var/lib/docker /var/lib/containerd`})
	return err
}

func removePrivilegedAptFile(ctx context.Context, path string) error {
	cleaned, err := tui.ValidateAptManagedPath(path)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "sudo", "-n", "rm", "-f", "--", cleaned) //nolint:gosec // path is validated against fixed APT directories
	output, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail != "" {
			return fmt.Errorf("remove %s: %w (%s)", cleaned, err, detail)
		}
		return fmt.Errorf("remove %s: %w", cleaned, err)
	}
	return nil
}

// aptSourceReferencedByOtherApp reports whether another application currently
// tracked as installed in repo declares targetPath as a key_name or source_name.
func aptSourceReferencedByOtherApp(repo types.Repository, settings config.CrossPlatformSettings, currentAppName, targetPath string) (string, bool) {
	if repo == nil || strings.TrimSpace(targetPath) == "" {
		return "", false
	}
	target := filepath.Clean(targetPath)
	installed, err := repo.ListApps()
	if err != nil {
		// Without the installed list a shared use can't be ruled out; keep the file.
		return "an installed application (lookup failed)", true
	}
	for _, tracked := range installed {
		if strings.EqualFold(tracked.Name, currentAppName) {
			continue
		}
		resolved, err := resolveUninstallApp(repo, settings, tracked.Name)
		if err != nil {
			resolved = tracked
		}
		for _, src := range resolved.AptSources {
			if (src.KeyName != "" && filepath.Clean(src.KeyName) == target) ||
				(src.SourceName != "" && filepath.Clean(src.SourceName) == target) {
				return tracked.Name, true
			}
		}
	}
	return "", false
}

// anyRemainingAptSourceReferencesKey reports whether /etc/apt/sources.list or
// any remaining .list or .sources file in /etc/apt/sources.list.d references
// cleanedKey. A source that cannot be inspected counts as a reference, so the
// keyring is kept.
func anyRemainingAptSourceReferencesKey(cleanedKey string) bool {
	references := func(path string) bool {
		content, err := readAptManagedFile(path)
		if err != nil {
			return !errors.Is(err, os.ErrNotExist)
		}
		return strings.Contains(string(content), cleanedKey)
	}
	if references("/etc/apt/sources.list") {
		return true
	}
	entries, err := readAptSourcesDir("/etc/apt/sources.list.d")
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".list") && !strings.HasSuffix(name, ".sources") {
			continue
		}
		if references(filepath.Join("/etc/apt/sources.list.d", name)) {
			return true
		}
	}
	return false
}

// cleanupAptSources removes only APT source files and keyrings that DevEx
// recorded as created for app, preserving modified source files, unowned files,
// and keyrings still needed by any kept or remaining source file.
func cleanupAptSources(ctx context.Context, app *types.AppConfig, repo types.Repository, settings config.CrossPlatformSettings, out, warnings io.Writer) error {
	// APT paths are POSIX paths; Windows never has APT sources to clean up.
	if len(app.AptSources) == 0 || runtime.GOOS == "windows" {
		return nil
	}
	appOwner := tui.NormalizeAptOwner(app.Name)
	var errs []error
	for _, source := range app.AptSources {
		sourceKept := false

		if source.SourceName != "" {
			owner, owned := tui.AptManagedFileOwner(repo, source.SourceName)
			if !owned || owner != appOwner {
				// Leave unrecorded or differently-owned sources alone silently.
				if _, statErr := statAptManagedFile(source.SourceName); statErr == nil {
					sourceKept = true
				}
			} else if cleanedSource, err := tui.ValidateAptManagedPath(source.SourceName); err == nil {
				if sharedOwner, shared := aptSourceReferencedByOtherApp(repo, settings, app.Name, cleanedSource); shared {
					log.Info("Keeping shared APT source", "path", cleanedSource, "used_by", sharedOwner)
					sourceKept = true
				} else {
					content, readErr := readAptManagedFile(cleanedSource)
					switch {
					case readErr == nil:
						if strings.TrimSpace(string(content)) != strings.TrimSpace(source.SourceRepo) {
							fmt.Fprintf(warnings, "  Warning: leaving APT source %s unchanged because its contents were modified\n", cleanedSource)
							sourceKept = true
						} else if err := removeAptManagedFile(ctx, cleanedSource); err != nil {
							errs = append(errs, fmt.Errorf("failed to remove APT source %s: %w", cleanedSource, err))
							sourceKept = true
						} else {
							fmt.Fprintf(out, "  Removed APT source %s\n", cleanedSource)
							if clearErr := tui.ClearAptManagedFile(repo, cleanedSource); clearErr != nil {
								log.Warn("Failed to clear APT source ownership record", "path", cleanedSource, "error", clearErr)
							}
						}
					case errors.Is(readErr, os.ErrNotExist):
						_ = tui.ClearAptManagedFile(repo, cleanedSource)
					default:
						errs = append(errs, fmt.Errorf("failed to read APT source %s: %w", cleanedSource, readErr))
						sourceKept = true
					}
				}
			}
		}

		if source.KeyName != "" {
			owner, owned := tui.AptManagedFileOwner(repo, source.KeyName)
			if !owned || owner != appOwner {
				continue
			}
			cleanedKey, err := tui.ValidateAptManagedPath(source.KeyName)
			if err != nil {
				continue
			}
			if sourceKept {
				log.Info("Keeping APT keyring because its source file was kept", "path", cleanedKey)
				continue
			}
			sharedKey := false
			if sharedOwner, used := aptSourceReferencedByOtherApp(repo, settings, app.Name, cleanedKey); used {
				log.Info("Keeping shared APT keyring", "path", cleanedKey, "used_by", sharedOwner)
				sharedKey = true
			} else if source.SourceName != "" {
				if sharedOwner, used := aptSourceReferencedByOtherApp(repo, settings, app.Name, source.SourceName); used {
					log.Info("Keeping APT keyring referenced via shared source", "path", cleanedKey, "used_by", sharedOwner)
					sharedKey = true
				}
			}
			if sharedKey {
				continue
			}
			if anyRemainingAptSourceReferencesKey(cleanedKey) {
				log.Info("Keeping APT keyring referenced by a remaining APT source file", "path", cleanedKey)
				continue
			}
			if _, statErr := statAptManagedFile(cleanedKey); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					_ = tui.ClearAptManagedFile(repo, cleanedKey)
					continue
				}
				errs = append(errs, fmt.Errorf("failed to stat APT keyring %s: %w", cleanedKey, statErr))
				continue
			}
			if err := removeAptManagedFile(ctx, cleanedKey); err != nil {
				errs = append(errs, fmt.Errorf("failed to remove APT keyring %s: %w", cleanedKey, err))
			} else {
				fmt.Fprintf(out, "  Removed APT keyring %s\n", cleanedKey)
				if clearErr := tui.ClearAptManagedFile(repo, cleanedKey); clearErr != nil {
					log.Warn("Failed to clear APT keyring ownership record", "path", cleanedKey, "error", clearErr)
				}
			}
		}
	}
	return errors.Join(errs...)
}
