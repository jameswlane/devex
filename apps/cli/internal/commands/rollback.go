package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func NewRollbackCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var (
		appName       string
		listOnly      bool
		force         bool
		restoreConfig bool
		restoreData   bool
	)

	cmd := &cobra.Command{
		Use:   "rollback",
		Short: "Recover a lifecycle run or restore an uninstalled application",
		Long: `The rollback command allows you to restore applications that were previously 
uninstalled by DevEx. It can restore the application package, configuration files,
data files, and services.

The rollback process includes:
  • Reinstalling the application using the original install method
  • Restoring configuration files and shell startup lines from backup, each file
    to its original path (optional)
  • Restoring data files from backup, each to its original path (optional)
  • Restarting services that were stopped during uninstall

Requirements:
  • The application must have been uninstalled with backup enabled
  • Backup files must still be available
  • Original package must still be available in repositories`,
		Example: `  # List available rollbacks
  devex rollback --list

  # Rollback a specific application
  devex rollback --app Redis

  # Rollback with config and data restoration
  devex rollback --app MySQL --restore-config --restore-data

  # Force rollback without confirmation
  devex rollback --app Docker --force`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			settings.Verbose = viper.GetBool("verbose")
			runID, _ := cmd.Flags().GetString("run")
			if runID != "" {
				format, _ := cmd.Flags().GetString("format")
				if format != "json" && format != "table" {
					return fmt.Errorf("unsupported format %q", format)
				}
				store, err := openTemplateStateStore()
				if err != nil {
					return err
				}
				defer store.Close()
				dryRun := viper.GetBool("dry-run")
				var executor templateexec.PluginExecutor
				if !dryRun {
					pb, err := bootstrap.NewPluginBootstrap(true)
					if err != nil {
						return err
					}
					if err := pb.Initialize(cmd.Context()); err != nil {
						return err
					}
					executor = pluginBootstrapExecutor{bootstrap: pb}
				}
				runtime := templateexec.NewExecutionRuntime(store, executor)
				runtime.Executors[templates.StepTypeApp] = templateexec.PluginStepExecutor{PluginExecutor: executor, Repository: repo}
				outcomes, recoveryErr := runtime.Rollback(cmd.Context(), runID, dryRun)
				if !dryRun {
					if err := markRestoredResources(cmd.Context(), store, runID, outcomes); err != nil {
						recoveryErr = errors.Join(recoveryErr, err)
					}
				}
				if format == "json" {
					if err := json.NewEncoder(cmd.OutOrStdout()).Encode(outcomes); err != nil {
						return err
					}
				} else {
					reportRollback(cmd.OutOrStdout(), &templateexec.ExecutionResult{RunID: runID, Rollback: outcomes})
				}
				return recoveryErr
			}

			format, _ := cmd.Flags().GetString("format")
			if format != "table" {
				return fmt.Errorf("--format %s requires --run", format)
			}
			if listOnly {
				return listRollbackHistory(repo)
			}

			if appName == "" {
				return fmt.Errorf("you must specify --app or use --list to see available rollbacks")
			}

			return runRollback(cmd.Context(), appName, force, restoreConfig, restoreData, repo, settings, cmd.OutOrStdout())
		},
	}

	cmd.Flags().String("run", "", "Compensate a recorded lifecycle run (use --dry-run to preview)")
	cmd.Flags().String("format", "table", "Output format (table, json) for --run")
	cmd.Flags().StringVar(&appName, "app", "", "Name of the application to rollback")
	cmd.Flags().BoolVar(&listOnly, "list", false, "List available rollbacks")
	cmd.Flags().BoolVar(&force, "force", false, "Skip confirmation prompts")
	cmd.Flags().BoolVar(&restoreConfig, "restore-config", false, "Restore configuration files and shell startup lines from backup")
	cmd.Flags().BoolVar(&restoreData, "restore-data", false, "Restore data files from backup")

	cmd.MarkFlagsMutuallyExclusive("run", "app")
	cmd.MarkFlagsMutuallyExclusive("run", "list")
	return cmd
}

func listRollbackHistory(repo types.Repository) error {
	// Color setup
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()

	fmt.Printf("%s Available Rollbacks\n\n", cyan("📋"))

	// Get uninstall history from backup manager
	bm := NewBackupManager(repo)
	backups, err := bm.ListBackups()
	if err != nil {
		return fmt.Errorf("failed to get rollback history: %w", err)
	}

	if len(backups) == 0 {
		fmt.Println("No rollback entries available.")
		fmt.Println("Applications must be uninstalled with --backup flag to enable rollback.")
		return nil
	}

	fmt.Printf("%-20s %-15s %-30s %s\n", "App Name", "Status", "Uninstall Date", "Backup Location")
	fmt.Printf("%-20s %-15s %-30s %s\n", "--------", "------", "--------------", "---------------")

	for _, backup := range backups {
		// Check if app is currently installed
		_, err := repo.GetApp(backup.AppName)
		status := "Available"
		statusColor := green
		if err == nil {
			status = "Already Installed"
			statusColor = yellow
		}

		if backup.damaged != nil {
			status = "Damaged"
			statusColor = red
		}

		fmt.Printf("%-20s %s %-30s %s\n",
			backup.AppName,
			statusColor(fmt.Sprintf("%-15s", status)),
			backup.CreatedAt.Format("2006-01-02 15:04:05"),
			backup.BackupPath,
		)
	}

	fmt.Printf("\nTotal: %d rollback entries\n", len(backups))
	fmt.Printf("\nUse '%s' to rollback a specific application.\n",
		green("devex rollback --app <app-name>"))

	return nil
}

// restoreConfigSource keeps a newer source of an application that is installed.
// Without one, an earlier rollback may have failed to write it.
func (b *BackupEntry) restoreConfigSource(repo types.Repository, installed bool) error {
	source := ""
	if b.Tracked {
		source = b.ConfigSource
	}
	if installed {
		current, err := inventory.ReadConfig(repo, b.AppName)
		if err != nil || current != "" || source == "" {
			return err
		}
	}
	return inventory.RestoreConfig(repo, b.AppName, source)
}

func runRollback(ctx context.Context, appName string, force bool, restoreConfig bool, restoreData bool, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dryRun := viper.GetBool("dry-run")
	// Color setup
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()

	selectedBackup, definition, err := resolveRollback(ctx, appName, repo, settings)
	if err != nil {
		return err
	}
	appName = selectedBackup.AppName
	cfg := definition.ToLegacyAppConfig()
	app := &cfg
	log.Info("Starting rollback process", "app", appName)

	fmt.Printf("%s Rolling back application: %s\n\n", cyan("🔄"), appName)

	// Check if app is already installed
	installed, err := repo.GetApp(appName)
	if installed != nil && err == nil && !force && !dryRun {
		fmt.Printf("%s Application '%s' is already installed.\n", yellow("⚠️"), appName)
		confirmed, err := askToConfirm(ctx, "Do you want to continue anyway? (y/N): ", "--force")
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Println("Rollback cancelled.")
			return nil
		}
	}

	fmt.Printf("Found backup from: %s\n", selectedBackup.CreatedAt.Format("2006-01-02 15:04:05"))
	fmt.Printf("Backup location: %s\n\n", selectedBackup.BackupPath)

	// Such an application is only its files and hooks, which the backup holds.
	configures := app.InstallMethod == types.InstallMethodConfig
	restoreConfig = restoreConfig || configures
	if _, ok := providers.Lookup(app.InstallMethod); !configures && (!ok || app.IsHookDrivenCurlpipe()) {
		return fmt.Errorf("unsupported install method: %s", app.InstallMethod)
	}
	if !providers.Policy(app.InstallMethod).Known {
		return providers.MissingPolicyError(app.InstallMethod)
	}
	if dryRun {
		if !configures {
			operation := strings.Join(append([]string{providers.PluginPrefix + app.InstallMethod, "install"}, app.Packages...), " ")
			fmt.Fprintf(out, "Would reinstall %s: %s (privileges determined by plugin)\n", appName, operation)
		}
		if restoreConfig {
			fmt.Fprintf(out, "Would restore configuration from %s\n", selectedBackup.BackupPath)
		}
		if restoreData {
			fmt.Fprintf(out, "Would restore data from %s\n", selectedBackup.BackupPath)
		}
		err := selectedBackup.restore(ctx, app, restoreConfig, restoreData, true, out)
		if !configures {
			fmt.Fprintf(out, "Would enable and start services: %s\n", strings.Join(getAppServicesForUninstall(app), ", "))
		}
		fmt.Fprintln(out, "Package availability and backup contents are not verified by this offline preview")
		return errors.Join(ctx.Err(), err)
	}

	if !force {
		confirmed, err := askToConfirm(ctx, "Do you want to proceed with rollback? (y/N): ", "--force")
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Println("Rollback cancelled.")
			return nil
		}
	}

	if !configures {
		fmt.Printf("%s Reinstalling application...\n", cyan("📦"))
		if err := installers.ReinstallPackage(ctx, *app, repo); err != nil {
			return fmt.Errorf("failed to reinstall application: %w", err)
		}
		fmt.Printf("  %s Application reinstalled successfully\n", green("✅"))
	}

	// A step that fails after this leaves the application installed, so the rest
	// still run.
	var failures []error

	finished := !selectedBackup.Unfinished
	if selectedBackup.Tracked {
		var receiptErr error
		err := inventory.RegisterInstalled(ctx, repo, definition, func(e error) { receiptErr = e })
		if err := errors.Join(err, receiptErr, tui.RecordLifecycle(repo, appName, finished && !configures)); err != nil {
			failures = append(failures, fmt.Errorf("failed to restore tracking: %w", err))
		}
	}
	if err := selectedBackup.restoreConfigSource(repo, installed != nil); err != nil {
		failures = append(failures, fmt.Errorf("failed to restore the configuration source: %w", err))
	}
	if err := selectedBackup.restore(ctx, app, restoreConfig, restoreData, false, out); err != nil {
		fmt.Fprintf(out, "  Could not finish restoring files: %s\n", indentLines(err))
		failures = append(failures, err)
	}
	// Until its files are back, the next install must apply them.
	if configures && selectedBackup.Tracked && finished && len(failures) == 0 {
		if err := tui.RecordLifecycle(repo, appName, true); err != nil {
			failures = append(failures, fmt.Errorf("failed to restore tracking: %w", err))
		}
	}

	fmt.Printf("%s Checking services...\n", cyan("🔧"))
	// Restoring files stopped them, so start them also after Ctrl-C.
	if err := restartAppServices(context.WithoutCancel(ctx), app); err != nil {
		fmt.Printf("  %s Warning: Failed to restart services: %s\n", yellow("⚠️"), indentLines(err))
		failures = append(failures, fmt.Errorf("failed to restart services: %w", err))
	} else {
		fmt.Printf("  %s Services checked and started if needed\n", green("✅"))
	}

	if len(failures) > 0 {
		fmt.Printf("\n%s Rollback finished with errors!\n", red("❌"))
		if configures {
			fmt.Printf("The configuration of '%s' was not fully restored.\n", appName)
		} else {
			fmt.Printf("Application '%s' was reinstalled, but some steps failed.\n", appName)
		}
		return fmt.Errorf("rollback of %s is incomplete: %w", appName, errors.Join(failures...))
	}

	fmt.Printf("\n%s Rollback completed successfully!\n", green("🎉"))
	fmt.Printf("Application '%s' has been restored.\n", appName)

	return nil
}

// restartAppServices makes app's services start on boot and starts them.
func restartAppServices(ctx context.Context, app *types.AppConfig) error {
	return systemctlAppUnits(ctx, app, "enable", "start")
}

func resolveRollback(ctx context.Context, name string, repo types.Repository, settings config.CrossPlatformSettings) (*BackupEntry, types.CrossPlatformApp, error) {
	var definition types.CrossPlatformApp
	if err := config.LoadCatalogOffline(ctx, settings); err != nil {
		return nil, definition, err
	}
	_, settings, _, err := configuredApplications(ctx, settings)
	if err != nil {
		return nil, definition, fmt.Errorf("failed to load rollback configuration: %w", err)
	}
	canonical, err := agentapi.CanonicalAppName(repo, settings, name)
	if err != nil {
		return nil, definition, err
	}
	backups, err := NewBackupManager(repo).ListBackups()
	if err != nil {
		return nil, definition, err
	}
	for i := range backups {
		b := &backups[i]
		for _, normalize := range []func(string) string{normalizeInstallLookup, types.AppSlug} {
			key := normalize(b.AppName)
			if key != "" && (key == normalize(canonical) || key == normalize(name)) {
				if b.damaged != nil {
					return nil, definition, fmt.Errorf("the newest backup of %s is damaged, nothing was changed: %w (to use an older backup, move this one out of %s)", b.AppName, b.damaged, filepath.Dir(b.BackupPath))
				}
				definition, err = b.definition(settings)
				return b, definition, err
			}
		}
	}
	return nil, definition, fmt.Errorf("no backup found for application '%s'", name)
}

func (b *BackupEntry) definition(settings config.CrossPlatformSettings) (types.CrossPlatformApp, error) {
	var def types.CrossPlatformApp
	if len(b.Definition) > 0 {
		if err := json.Unmarshal(b.Definition, &def); err != nil {
			return def, err
		}
		if def.Name != b.AppName {
			return def, fmt.Errorf("saved definition does not match %s", b.AppName)
		}
		if len(def.Install) > 0 {
			if matched, ok := matchCrossPlatformAppToReceipt(def, b.Receipt); ok {
				return matched, nil
			}
			// As in uninstall, the catalog may still have the receipt's channel.
		}
	}
	def, ok := catalogEntry(settings, b.AppName)
	if !ok {
		return def, fmt.Errorf("cannot resolve rollback for %s: application not found", b.AppName)
	}
	channel := channels.InferRecordedChannel(b.Receipt, def)
	chosen, _, err := channels.Resolve(def, channels.PreferencesFromViper(), channel)
	return chosen, err
}

func (b *BackupEntry) loadLegacy(src *os.Root, app *types.AppConfig, config, data, dry bool, out io.Writer) error {
	configs, paths, err := backupPaths(app, configfiles.Result{})
	if err != nil {
		return err
	}
	var failures []error
	if config {
		if !shellActions(*app).Empty() {
			fmt.Fprintln(out, "  This backup did not record shell startup lines.")
		}
		if err := b.legacyFiles(src, configKind, configs, dry, out); err != nil {
			failures = append(failures, fmt.Errorf("failed to restore config files: %w", err))
		}
	}
	if data {
		if err := b.legacyFiles(src, dataKind, paths, dry, out); err != nil {
			failures = append(failures, fmt.Errorf("failed to restore data files: %w", err))
		}
	}
	return errors.Join(failures...)
}

func (b *BackupEntry) selectFiles(config, data, dry bool, out io.Writer) []backupFile {
	var files []backupFile
	found := map[string]bool{}
	for _, f := range b.Files {
		if (config && f.Kind == configKind) || (data && f.Kind == dataKind) {
			files = append(files, f)
			found[f.Kind] = true
			if dry {
				fmt.Fprintf(out, "  Would restore %s\n", f.Path)
			}
		}
	}
	if config && !found[configKind] {
		fmt.Fprintln(out, "  No configuration files in this backup.")
	}
	if data && !found[dataKind] {
		fmt.Fprintln(out, "  No data files in this backup.")
	}
	return files
}

func (b *BackupEntry) restore(ctx context.Context, app *types.AppConfig, config, data, dry bool, out io.Writer) error {
	src, err := os.OpenRoot(b.BackupPath)
	if err != nil {
		return err
	}
	defer src.Close()
	var planErr error
	if b.legacy {
		planErr = b.loadLegacy(src, app, config, data, dry, out)
	}
	files := b.selectFiles(config, data, dry, out)
	if dry && config {
		planErr = errors.Join(planErr, b.restoreStartup(ctx, app, true, out))
	}
	if dry {
		if planErr != nil {
			fmt.Fprintf(out, "  Cannot restore: %v\n", planErr)
		}
		return planErr
	}
	var fileErr, hookErr error
	if len(files) > 0 {
		if _, err := stopActiveUnits(ctx, app); err != nil {
			fileErr = fmt.Errorf("no files were restored, because a running service could not be stopped: %w", err)
		} else {
			fileErr = b.restoreFiles(ctx, src, files, out)
		}
	}
	if config {
		hookErr = b.restoreStartup(ctx, app, false, out)
		switch {
		case len(b.Units) == 0:
		case fileErr != nil:
			hookErr = errors.Join(hookErr, fmt.Errorf("the systemd user units of %s were not started, because not all files were restored", app.Name))
		default:
			hookErr = errors.Join(hookErr, systemduser.Reactivate(ctx, app.Name, b.Units))
		}
	}
	return errors.Join(planErr, fileErr, b.restoreRecord(src), hookErr)
}

func (b *BackupEntry) restoreStartup(ctx context.Context, app *types.AppConfig, dry bool, out io.Writer) error {
	var failures []error
	for _, profile := range b.Profiles {
		for _, line := range profile.Entries {
			hook := types.InstallCommand{ShellInit: map[string]string{shellrc.PowerShell: line}}
			failures = append(failures, restoreHook(shellrc.WithProfile(ctx, profile.Path), app.Name, hook, dry, out))
		}
	}
	for _, shell := range b.Shells {
		var hooks []types.InstallCommand
		for _, line := range b.Startup[shell] {
			hooks = append(hooks, types.InstallCommand{ShellInit: map[string]string{shell: line}})
		}
		if hooks == nil { // a backup from before DevEx saved the lines
			hooks = slices.Concat(app.PreInstall, app.PostInstall)
		}
		for _, hook := range hooks {
			if err := restoreHook(shellrc.WithShell(ctx, shell), app.Name, hook, dry, out); err != nil {
				failures = append(failures, fmt.Errorf("restore %s startup: %w", shell, err))
			}
		}
	}
	return errors.Join(failures...)
}

func restoreHook(ctx context.Context, name string, hook types.InstallCommand, dry bool, out io.Writer) error {
	if !dry {
		return shellrc.InstallHook(ctx, name, hook)
	}
	plan, err := shellrc.PreviewHook(ctx, hook)
	if err != nil {
		return err
	}
	for _, action := range plan.Actions {
		if !action.Present {
			fmt.Fprintf(out, "  Would restore %s to %s\n", terminalText(action.Entry), terminalText(action.File))
		}
	}
	var failures []error
	for _, failure := range plan.Failures {
		failures = append(failures, errors.New(failure))
	}
	return errors.Join(failures...)
}
