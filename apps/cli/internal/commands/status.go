package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func NewStatusCmdWithPluginProvider(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		apps           []string
		all            bool
		category       string
		format         string
		verbose        bool
		fix            bool
		noTUI          bool
		templateID     string
		answers        []string
		answerFiles    []string
		nonInteractive bool
		runRef         string
	)

	cmd := &cobra.Command{SilenceUsage: true,
		Use:   "status",
		Short: "Check the status of installed applications",
		Args:  cobra.NoArgs,
		Long: `Check the installation status and health of applications.

Examples:
  # Check single application
  devex status --app docker
  
  # Check multiple applications
  devex status --app "git,docker,python"
  
  # Check all installed applications
  devex status --all
  
  # Check applications by category
  devex status --category "Development Tools"
  
  # Get JSON output for automation
  devex status --app docker --format json

Without --app, --all, or --category, status checks every application DevEx
has recorded as installed.

Status checks PATH for the declared executable and asks it for a version
when the provider returns none. Set verify.status_commands by channel or
use its default key to name the executable for all channels.

Status checks the package source against distribution repositories and
sources declared by the application. Use repo_id for DNF, YUM and Zypper,
tap for Homebrew, remote for Flatpak, and repo/package for Pacman. Pacman
reports which repository carries the package now.

Exit codes:
  0  every checked application is healthy, has warnings, or cannot be checked (unknown)
  1  at least one checked application is not installed or reported an error,
     or an --app name is not known to DevEx

Warnings go to stderr, so --format json|yaml output on stdout stays parseable.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if templateID != "" {
				return executeTemplateLifecycle(cmd.Context(), templateID, templates.LifecycleStatus, templateLifecycleOptions{
					Out:            cmd.OutOrStdout(),
					Answers:        answers,
					AnswerFiles:    answerFiles,
					NonInteractive: nonInteractive,
					DryRun:         dryRunRequested(),
					Format:         format,
					Run:            runRef,
				}, settings, getPluginBootstrap)
			}

			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			// Resolve names from the local cache or the bundled catalog, so
			// status works before devex init writes a configuration. Status
			// never contacts the registry or writes a cache.
			if err := config.LoadCatalogOffline(ctx, settings); err != nil {
				return fmt.Errorf("load application catalog: %w", err)
			}
			if !fix {
				versions := map[string]string{}
				probe := func(ctx context.Context, app types.AppConfig) (bool, error) {
					installed, version, probeErr := statusProbeWithVersion(ctx, app)
					if installed && version != "" {
						versions[app.Name] = version
					}
					return installed, probeErr
				}
				results, err := agentapi.Status(ctx, settings, repo, agentapi.StatusRequest{Names: apps, Category: category, Diagnose: statusDiagnosticsWithVersions(repo, verbose, versions)}, probe)
				if format == "json" {
					if len(results) == 0 && err != nil && agentapi.APIError(err).Category != "not_found" {
						return writeAPIJSON(cmd, nil, err)
					}
					encoder := json.NewEncoder(cmd.OutOrStdout())
					encoder.SetIndent("", "  ")
					if e := encoder.Encode(results); e != nil {
						return e
					}
					return err
				}
				if format == "yaml" {
					if e := yaml.NewEncoder(cmd.OutOrStdout()).Encode(results); e != nil {
						return e
					}
					return err
				}
				if format != "table" && format != "" {
					return fmt.Errorf("unsupported format %q", format)
				}
				if len(results) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No applications to check")
				} else {
					outputTable(results, verbose)
					printMissingPluginHints(cmd.ErrOrStderr(), results)
				}
				return err
			}
			if format == "json" {
				return writeAPIJSON(cmd, nil, &agentapi.Error{Category: "invalid_request", Message: "--fix is not supported with JSON inspection"})
			}
			return runStatus(cmd.ErrOrStderr(), repo, settings, apps, all, category, format, verbose, fix)
		},
	}

	cmd.Flags().StringSliceVarP(&apps, "app", "a", []string{}, "Specific applications to check")
	cmd.Flags().BoolVar(&all, "all", false, "Check all installed applications")
	cmd.Flags().StringVarP(&category, "category", "c", "", "Check applications by category")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show detailed status information")
	cmd.Flags().BoolVar(&fix, "fix", false, "Attempt to fix common issues")
	// --no-tui is kept so existing scripts keep working; status prints plain output either way.
	cmd.Flags().BoolVar(&noTUI, "no-tui", false, "Accepted for compatibility; status always prints plain output")
	_ = cmd.Flags().MarkHidden("no-tui")
	cmd.Flags().StringVar(&templateID, "template", "", "Check a DevEx lifecycle template by ID or path")
	cmd.Flags().StringArrayVar(&answers, "answer", nil, "Template input answer in key=value form")
	cmd.Flags().StringArrayVar(&answerFiles, "answers", nil, "YAML file containing template input answers")
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "Fail instead of prompting for missing template inputs")
	cmd.Flags().StringVar(&runRef, "run", "latest", "Template install run to inspect (latest or run ID)")
	for _, flag := range []string{"app", "all", "category", "fix"} {
		cmd.MarkFlagsMutuallyExclusive("template", flag)
	}

	return cmd
}

func runStatus(errOut io.Writer, repo types.Repository, settings config.CrossPlatformSettings, apps []string, all bool, category string, format string, verbose bool, fix bool) error {
	ctx := context.Background()

	// Resolve applications defined by --config exactly as install does, so
	// apps installed from a config file can be checked from the same file.
	if _, merged, ok, err := configuredApplications(ctx, settings); err != nil {
		return err
	} else if ok {
		settings = merged
	}

	var appsToCheck []types.AppConfig
	unknownApps := 0

	// Determine which applications to check. Without --app or --category,
	// check every application DevEx has recorded as installed.
	switch {
	case category != "":
		installedApps, err := listTrackedApps(repo, settings)
		if err != nil {
			return err
		}

		for _, app := range installedApps {
			if strings.EqualFold(app.Category, category) {
				appsToCheck = append(appsToCheck, app)
			}
		}

	case len(apps) > 0:
		// Get specific applications
		for _, name := range agentapi.SplitNames(apps) {
			app, err := agentapi.RequestedApplication(repo, settings, name)
			if err != nil {
				return err
			}
			if app == nil {
				// Warnings go to stderr so JSON/YAML output on stdout stays parseable.
				fmt.Fprintf(errOut, "Warning: Unknown application '%s': not tracked by DevEx and not found in configuration\n", name)
				unknownApps++
				continue
			}
			appsToCheck = append(appsToCheck, resolveTrackedApp(repo, settings, *app))
		}

	default:
		installedApps, err := listTrackedApps(repo, settings)
		if err != nil {
			return err
		}
		appsToCheck = installedApps
	}

	if len(appsToCheck) == 0 {
		if format == "table" || format == "" {
			fmt.Println("No applications to check")
		} else if err := outputResults([]status.AppStatus{}, format, verbose); err != nil {
			return err
		}
		if unknownApps > 0 {
			return fmt.Errorf("%d requested application(s) are not known to DevEx", unknownApps)
		}
		return nil
	}

	// Check status for each application
	drift := agentapi.ConfigDrift(ctx, settings, repo, appsToCheck)
	results := make([]status.AppStatus, 0, len(appsToCheck))
	for _, app := range appsToCheck {
		appStatus := checkAppStatus(ctx, &app, repo, settings, verbose)
		appStatus.ConfigDrift = drift[app.Name]
		reason := unresolvedChannelReason(repo, settings, app)
		if reason != "" {
			appStatus.Issues = []string{"Recorded install channel cannot be resolved: " + reason}
		} else if note := channelDriftNote(repo, settings, app.Name); note != "" {
			appStatus.Issues = append(appStatus.Issues, note)
			if appStatus.Status == "healthy" {
				appStatus.Status = "warning"
			}
		}

		// Attempt fixes if requested. Installed is only set when the check ran
		// and found the app; after a failed or impossible check there is
		// nothing DevEx knows how to repair.
		if fix && reason == "" && appStatus.Installed && len(appStatus.Issues) > 0 {
			attemptFixes(ctx, errOut, &app, &appStatus)
		}

		results = append(results, appStatus)
	}

	if err := outputResults(results, format, verbose); err != nil {
		return err
	}
	if format == "table" || format == "" {
		printMissingPluginHints(errOut, results)
	}

	// Exit non-zero when any application is in an error state so scripts and
	// CI can rely on the status command.
	if err := statusErrorSummary(results); err != nil {
		return err
	}
	if unknownApps > 0 {
		return fmt.Errorf("%d requested application(s) are not known to DevEx", unknownApps)
	}
	return nil
}

// statusErrorSummary returns an error naming how many results are missing or
// in the "error" state, or nil when there are none. The command exits 1 when it
// returns an error.
func statusErrorSummary(results []status.AppStatus) error {
	missing, failed := 0, 0
	for _, result := range results {
		switch result.Status {
		case "not_installed":
			missing++
		case "error":
			failed++
		}
	}
	if missing+failed == 0 {
		return nil
	}
	return fmt.Errorf("%d of %d application(s) not installed or in error (%d not installed, %d errors)",
		missing+failed, len(results), missing, failed)
}

// listTrackedApps returns the applications recorded as installed, with their
// install details filled in from configuration.
func listTrackedApps(repo types.Repository, settings config.CrossPlatformSettings) ([]types.AppConfig, error) {
	installedApps, err := repo.ListApps()
	if err != nil {
		return nil, fmt.Errorf("failed to list installed apps: %w", err)
	}
	for i := range installedApps {
		installedApps[i] = resolveTrackedApp(repo, settings, installedApps[i])
	}
	return installedApps, nil
}

// unresolvedChannelReason explains why app has no install method when its
// recorded channel cannot be resolved, or returns "" otherwise.
func unresolvedChannelReason(repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig) string {
	if app.InstallMethod != "" || repo == nil {
		return ""
	}
	normalized := normalizeInstallLookup(app.Name)
	for _, entry := range settings.GetAllApps() {
		if normalizeInstallLookup(entry.Name) == normalized {
			if _, _, err := channels.StatusDefinition(repo, entry, true, app.Name); err != nil {
				return err.Error()
			}
			return ""
		}
	}
	if _, _, err := channels.StatusDefinition(repo, types.CrossPlatformApp{}, false, app.Name); err != nil {
		return err.Error()
	}
	return ""
}

// channelDriftNote reports when name's recorded install channel differs
// from the one the user's config (channels: or stack:) now chooses.
func channelDriftNote(repo types.Repository, settings config.CrossPlatformSettings, name string) string {
	if repo == nil {
		return ""
	}
	normalized := normalizeInstallLookup(name)
	for _, entry := range settings.GetAllApps() {
		if normalizeInstallLookup(entry.Name) == normalized {
			return channels.DriftNote(repo, entry, channels.PreferencesFromViper())
		}
	}
	return ""
}

// resolveTrackedApp fills in install details for an application recorded in
// the database. A saved definition or install receipt wins over configured
// channel preferences so status inspects the channel that is actually installed.
func resolveTrackedApp(repo types.Repository, settings config.CrossPlatformSettings, app types.AppConfig) types.AppConfig {
	normalized := normalizeInstallLookup(app.Name)
	var catalog types.CrossPlatformApp
	inCatalog := false
	for _, entry := range settings.GetAllApps() {
		if normalizeInstallLookup(entry.Name) == normalized {
			catalog, inCatalog = entry, true
			break
		}
	}
	definition, found, err := channels.StatusDefinition(repo, catalog, inCatalog, app.Name)
	if err != nil {
		// The recorded channel cannot be resolved: no install method, so
		// status reports it as unknown rather than probe another channel.
		var bare types.AppConfig
		bare.Name = app.Name
		bare.Category = app.Category
		if bare.Category == "" && inCatalog {
			bare.Category = catalog.Category
		}
		return bare
	}
	if found {
		resolved := definition.ToLegacyAppConfig()
		resolved.Name = app.Name
		return resolved
	}
	if inCatalog {
		resolved := catalog.ToLegacyAppConfig()
		resolved.Name = app.Name
		return resolved
	}
	if app.InstallMethod != "" && (app.InstallCommand != "" || len(app.Packages) > 0) {
		return app
	}
	configured, err := settings.GetApplicationByName(app.Name)
	if err != nil || configured == nil {
		return app
	}
	resolved := *configured
	resolved.Name = app.Name
	return resolved
}

type providerItemVersionQuerier interface {
	IsInstalledItemVersion(appName string, providerConfig map[string]any) (bool, string, error)
}

type packageVersionQuerier interface {
	IsInstalledWithVersion(command string) (bool, string, error)
}

// statusProbeWithVersion asks an application's provider plugin whether it is installed,
// then looks where its installer recorded putting it, which the plugin does
// not know about.
func statusProbeWithVersion(ctx context.Context, app types.AppConfig) (bool, string, error) {
	if homebrew.IsApp(app.Name) {
		if homebrew.Present() {
			return true, homebrew.Version(ctx), nil
		}
		return false, "", nil
	}
	installed, version, err := probeAppInstalledWithVersion(ctx, app)
	if installed || err != nil {
		return installed, version, err
	}
	return presence.InRecordedDir(types.InstallOption{Provider: app.InstallMethod, Config: app.ProviderConfig}), "", nil
}

// probeAppInstalledWithVersion distinguishes an unsupported item from a failed
// probe and returns any version reported by the provider plugin.
func probeAppInstalledWithVersion(ctx context.Context, app types.AppConfig) (bool, string, error) {
	supported, err := installers.HasInstalledQuery(ctx, app.InstallMethod, app.ProviderConfig)
	if err != nil {
		return false, "", &agentapi.Error{Category: "plugin_unavailable", Message: err.Error()}
	}
	if !supported {
		return false, "", &agentapi.Error{Category: "unsupported", Message: noInstalledCheckMessage(app.InstallMethod)}
	}
	installer := nativeInstaller(installers.WithItemScope(ctx, app.InstallScope), app.InstallMethod)
	if installer == nil {
		return false, "", &agentapi.Error{Category: "plugin_unavailable", Message: fmt.Sprintf("No installer available for install method %q; check that its package-manager plugin is installed", app.InstallMethod)}
	}
	if installers.UsesStructuredProviderItem(ctx, app.InstallMethod, app.ProviderConfig) {
		if querier, ok := installer.(providerItemVersionQuerier); ok {
			return querier.IsInstalledItemVersion(app.Name, app.ProviderConfig)
		}
		if querier, ok := installer.(providerItemQuerier); ok {
			installed, err := querier.IsInstalledItem(app.Name, app.ProviderConfig)
			return installed, "", err
		}
	}
	return packagesOrCopyInstalledWithVersion(ctx, installer, app)
}

// packagesOrCopyInstalledWithVersion reports whether app's packages are
// installed, or a copy under one of its installed_ids, along with any version
// reported by the provider plugin.
func packagesOrCopyInstalledWithVersion(ctx context.Context, installer types.BaseInstaller, app types.AppConfig) (bool, string, error) {
	query := func(inst types.BaseInstaller, command string) (bool, string, error) {
		if querier, ok := inst.(packageVersionQuerier); ok {
			return querier.IsInstalledWithVersion(command)
		}
		installed, err := inst.IsInstalled(command)
		return installed, "", err
	}
	installed, version, err := query(installer, app.PackageQueryCommand())
	for i, id := range (types.InstallOption{Config: app.ProviderConfig}).InstalledIDs() {
		if installed || err != nil {
			break
		}
		// Another installer chose this copy's scope, so any scope counts.
		if i == 0 && app.InstallScope != "" {
			installer = nativeInstaller(ctx, app.InstallMethod)
			if installer == nil {
				return false, "", fmt.Errorf("no installer for %s", app.InstallMethod)
			}
		}
		other := types.AppConfig{InstallMethod: app.InstallMethod, Packages: []string{id}}
		installed, version, err = query(installer, other.PackageQueryCommand())
	}
	return installed, version, err
}

// pluginUnavailableIssue starts the issue --fix reports when a check cannot
// load the package-manager plugin it needs.
const pluginUnavailableIssue = "Package-manager plugin unavailable: "

// printMissingPluginHints tells the user how to install the package-manager
// plugin a status check needed but could not load, such as on a profile where
// devex init or install has not downloaded any plugins yet.
func printMissingPluginHints(w io.Writer, results []status.AppStatus) {
	seen := map[string]bool{}
	for _, result := range results {
		if result.InstallMethod == "" || seen[result.InstallMethod] {
			continue
		}
		for _, issue := range result.Issues {
			if issue != "plugin_unavailable" && !strings.HasPrefix(issue, pluginUnavailableIssue) {
				continue
			}
			seen[result.InstallMethod] = true
			plugin := providers.PluginPrefix + result.InstallMethod
			fmt.Fprintf(w, "Hint: DevEx needs the %s plugin to check %s applications; install it with 'devex plugin install %s' and run status again.\n", plugin, result.InstallMethod, plugin)
			break
		}
	}
}

// addConfigFileStatus reports the files that the app's install placed and that
// are gone. One the user has changed is theirs, so it isn't an issue.
func addConfigFileStatus(name string, appStatus *status.AppStatus) {
	record, err := configfiles.ReadResult(name)
	appStatus.ConfigStatus = err == nil
	if err != nil {
		appStatus.Issues = append(appStatus.Issues, status.FailedCheck("configuration files", err))
	}
	for _, file := range record.Files {
		state, err := configfiles.CopyState(file)
		switch {
		case err != nil:
			appStatus.Issues = append(appStatus.Issues, status.FailedCheck(file.Destination, err))
		case state == "missing":
			appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Configuration file %s is missing. DevEx leaves it deleted.", file.Destination))
		default:
			continue
		}
		appStatus.ConfigStatus = false
	}
}

// Issues for checks that failed to run, as opposed to checks that ran and
// found something missing or stopped.
const (
	failedDependencyIssue = "Failed to check dependency "
	failedServiceIssue    = "Failed to check service: "
)

func noInstalledCheckMessage(method string) string {
	return fmt.Sprintf("Install method %q has no installed-state check and the application declares no installed_binary", method)
}

func checkAppStatus(ctx context.Context, app *types.AppConfig, repo types.Repository, settings config.CrossPlatformSettings, verbose bool) status.AppStatus {
	appStatus := status.AppStatus{
		Name:          app.Name,
		InstallMethod: app.InstallMethod,
		Status:        "unknown",
		Issues:        []string{},
	}

	// Check if app is installed
	// "unknown" means DevEx cannot check the application; "error" is kept for
	// checks that ran and failed, which make the command exit non-zero.
	if app.InstallMethod == "" {
		appStatus.Status = "unknown"
		appStatus.Issues = append(appStatus.Issues, "Install method unknown: the application is not in the DevEx configuration")
		return appStatus
	}

	var pluginVersion string
	installed, err := agentapi.ProbeInstalled(ctx, repo, *app, func(ctx context.Context, probed types.AppConfig) (bool, error) {
		ok, version, probeErr := statusProbeWithVersion(ctx, probed)
		if ok && version != "" {
			pluginVersion = version
		}
		return ok, probeErr
	})
	var unchecked *agentapi.Error
	if errors.As(err, &unchecked) && unchecked.Category == "unsupported" {
		appStatus.Status = "unknown"
		appStatus.Issues = append(appStatus.Issues, unchecked.Message)
		addUserUnitStatus(ctx, &appStatus)
		return appStatus
	}
	if errors.As(err, &unchecked) && unchecked.Category == "plugin_unavailable" {
		appStatus.Status = "error"
		appStatus.Issues = append(appStatus.Issues, pluginUnavailableIssue+unchecked.Message)
		return appStatus
	}
	if err != nil {
		appStatus.Status = "error"
		appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Failed to check installation: %v", err))
		return appStatus
	}

	appStatus.Installed = installed
	if pluginVersion != "" {
		appStatus.Version = pluginVersion
	}

	if !appStatus.Installed {
		appStatus.Status = "not_installed"
		return appStatus
	}

	diagnoseInstalledApp(ctx, app, repo, settings, verbose, &appStatus)

	// Determine overall status
	switch {
	case len(appStatus.Issues) == 0:
		appStatus.Status = "healthy"
	case containsCriticalIssue(appStatus.Issues):
		appStatus.Status = "error"
	default:
		appStatus.Status = "warning"
	}

	return appStatus
}

// statusDiagnosticsWithVersions runs the checks --fix reports for an installed
// application on plain status too, without repairing anything. Issues found
// here set the result to warning or error; an earlier note such as channel
// drift does not.
func statusDiagnosticsWithVersions(repo types.Repository, verbose bool, versions map[string]string) agentapi.StatusDiagnose {
	return func(ctx context.Context, settings config.CrossPlatformSettings, app types.AppConfig, appStatus *status.AppStatus) {
		if !appStatus.Installed { // it can't be checked, but its units can
			addUserUnitStatus(ctx, appStatus)
			return
		}
		if v := strings.TrimSpace(versions[app.Name]); v != "" {
			appStatus.Version = v
		}
		before := len(appStatus.Issues)
		diagnoseInstalledApp(ctx, &app, repo, settings, verbose, appStatus)
		found := appStatus.Issues[before:]
		switch {
		case len(found) == 0:
		case containsCriticalIssue(found):
			appStatus.Status = "error"
		default:
			appStatus.Status = "warning"
		}
	}
}

var desktopState = dockerdesktop.State

// diagnoseDockerDesktop says what Docker Desktop still waits for. The other
// checks look for Docker Engine's socket, services and groups on Linux.
func diagnoseDockerDesktop(ctx context.Context, app *types.AppConfig, appStatus *status.AppStatus) {
	state := desktopState(ctx)
	if strings.TrimSpace(appStatus.Version) == "" {
		appStatus.Version = getAppVersion(ctx, app)
	}
	appStatus.PathStatus = checkInPath(statusCommand(app))
	appStatus.HealthCheckResult = "healthy"
	appStatus.ConfigStatus = true
	if state != dockerdesktop.Ready {
		appStatus.HealthCheckResult = string(state)
		appStatus.Issues = append(appStatus.Issues, string(state))
	}
	// Docker's installer turns on Windows features without saying that they wait
	// for a restart.
	appStatus.RestartRequired = state == dockerdesktop.NeedsRestart
	appStatus.UninstallInfo = collectUninstallInfo(app, nil)
}

// diagnoseInstalledApp adds version, dependency, PATH, service, configuration,
// integrity and health details to an installed application's status.
func diagnoseInstalledApp(ctx context.Context, app *types.AppConfig, repo types.Repository, settings config.CrossPlatformSettings, verbose bool, appStatus *status.AppStatus) {
	configures := app.InstallMethod == types.InstallMethodConfig
	if types.CatalogOS() != "linux" && strings.EqualFold(app.Name, "docker") && !configures && !status.InContainer(app) {
		diagnoseDockerDesktop(ctx, app, appStatus)
		return
	}
	if installers.TakeRestartRequired(app.Name) {
		appStatus.RestartRequired = true
		appStatus.Issues = append(appStatus.Issues, "Restart Windows to finish")
	}
	// Get version information
	if !configures && strings.TrimSpace(appStatus.Version) == "" {
		appStatus.Version = getAppVersion(ctx, app)
	}
	if verbose && !configures {
		appStatus.LatestVersion = "check manually" // Placeholder for now
	}

	// Check dependencies
	if len(app.Dependencies) > 0 {
		appStatus.Dependencies = checkDependencies(ctx, app.Dependencies, repo, settings)
		for _, dep := range appStatus.Dependencies {
			switch dep.Status {
			case "error":
				appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("%s%s: %s", failedDependencyIssue, dep.Name, dep.Error))
			case "not_installed":
				appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Missing dependency: %s", dep.Name))
			}
		}
	}

	if configures {
		// The checks below look for a program with the app's name, which DevEx
		// only configures.
		if tui.LifecycleUnfinished(repo, app.Name) {
			appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Its last install did not finish; run 'devex install %s' to apply the configuration", app.Name))
		}
		addConfigFileStatus(app.Name, appStatus)
		addUserUnitStatus(ctx, appStatus)
		appStatus.UninstallInfo = collectUninstallInfo(app, appStatus.Services)
		return
	}

	// Check if app is in PATH
	appStatus.PathStatus = checkInPath(statusCommand(app))
	if !appStatus.PathStatus && shouldBeInPath(app) && !status.InContainer(app) {
		appStatus.Issues = append(appStatus.Issues, "Application not found in PATH")
	}

	// Check services (for apps like Docker, MySQL, etc.)
	if services := getAppServices(app); len(services) > 0 {
		appStatus.Services = checkServices(ctx, services)
		// Critical services of one application are alternative names for the
		// same service, so one that runs is enough.
		running := slices.ContainsFunc(appStatus.Services, func(svc status.ServiceStatus) bool {
			return svc.Active && isServiceCritical(app, svc.Name)
		})
		for _, svc := range appStatus.Services {
			if running || !isServiceCritical(app, svc.Name) {
				continue
			}
			switch svc.Status {
			case "error":
				appStatus.Issues = append(appStatus.Issues, failedServiceIssue+svc.Name)
			case "inactive":
				appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Service not running: %s", svc.Name))
			}
		}
	}

	// Check configuration validity
	configValid := checkAppConfiguration(ctx, app)
	appStatus.ConfigStatus = configValid
	if !configValid {
		appStatus.Issues = append(appStatus.Issues, "Configuration validation failed")
	}

	// Check permissions
	permissionIssues := checkAppPermissions(ctx, app)
	if len(permissionIssues) > 0 {
		appStatus.Issues = append(appStatus.Issues, permissionIssues...)
	}

	// Check file integrity
	fileIntegrityIssues := status.CheckFileIntegrity(ctx, app)
	if len(fileIntegrityIssues) > 0 {
		appStatus.Issues = append(appStatus.Issues, fileIntegrityIssues...)
	}

	// Check repository status
	repositoryIssues := status.CheckRepositoryStatus(ctx, app)
	if len(repositoryIssues) > 0 {
		appStatus.Issues = append(appStatus.Issues, repositoryIssues...)
	}

	// Collect performance metrics
	if appStatus.Installed {
		performance, err := status.CollectPerformanceMetrics(ctx, app)
		if err != nil {
			appStatus.Issues = append(appStatus.Issues, status.FailedCheck("performance", err))
		}
		appStatus.Performance = performance
	}

	// Analyze logs for issues
	logIssues := status.AnalyzeApplicationLogs(ctx, app)
	if len(logIssues) > 0 {
		appStatus.Issues = append(appStatus.Issues, logIssues...)
	}

	// Check security and updates
	securityIssues := status.CheckSecurityAndUpdates(ctx, app)
	if len(securityIssues) > 0 {
		appStatus.Issues = append(appStatus.Issues, securityIssues...)
	}

	// Run app-specific health checks
	healthResult := status.RunHealthCheck(ctx, app)
	appStatus.HealthCheckResult = healthResult
	if healthResult != "healthy" && healthResult != "" {
		appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Health check failed: %s", healthResult))
	}

	// Also check the systemd logs of the services the host has
	for _, service := range appStatus.Services {
		appStatus.Issues = append(appStatus.Issues, status.AnalyzeSystemdLogs(ctx, service.Name)...)
	}

	addUserUnitStatus(ctx, appStatus)

	// Checks that can't run for the same reason say so once.
	var issues []string
	for _, issue := range appStatus.Issues {
		if !status.CouldNotCheck(issue) || !slices.Contains(issues, issue) {
			issues = append(issues, issue)
		}
	}
	appStatus.Issues = issues

	// Collect uninstall-related information
	if appStatus.Installed {
		appStatus.UninstallInfo = collectUninstallInfo(app, appStatus.Services)
	}
}

func outputResults(results []status.AppStatus, format string, verbose bool) error {
	switch strings.ToLower(format) {
	case "json":
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(results)

	case "yaml":
		encoder := yaml.NewEncoder(os.Stdout)
		defer encoder.Close()
		return encoder.Encode(results)

	case "table", "":
		outputTable(results, verbose)
		return nil

	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func duplicatesDrift(result status.AppStatus, issue string) bool {
	return slices.ContainsFunc(result.ConfigDrift, func(d status.ConfigDrift) bool {
		return d.Kind == agentapi.ConfigMissing && strings.HasPrefix(issue, "Configuration file "+d.Path+" is missing")
	})
}

const (
	statusTableWidth          = 80
	maxStatusTableVersionCol  = 20
	minStatusTableIssuesWidth = 10 // len("1 issue(s)")
	maxStatusTableBulletRunes = 200
)

var ansiEscapePattern = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// needsUserAction reports whether issue is a DevEx-generated next step for
// the user, so the table prints it without requiring --verbose. Arbitrary
// service or log lines are excluded even when they contain command phrases.
func needsUserAction(result status.AppStatus, issue string) bool {
	if result.RestartRequired && issue == "Restart Windows to finish" {
		return false
	}
	if channels.IsDriftNote(issue) || dockerdesktop.IsActionable(issue) {
		return true
	}
	switch {
	case issue == "Restart Windows to finish":
		return true
	case issue == "User not in docker group - requires 'sudo usermod -aG docker $USER'":
		return true
	case issue == "SSH directory permissions incorrect (should be 700)":
		return true
	case strings.HasPrefix(issue, "SSH key ") && strings.HasSuffix(issue, " permissions incorrect (should be 600)"):
		return true
	case strings.HasPrefix(issue, "Its last install did not finish; run 'devex install ") &&
		strings.HasSuffix(issue, "' to apply the configuration"):
		return true
	case strings.HasPrefix(issue, pluginUnavailableIssue) &&
		(strings.Contains(issue, "run 'devex plugin ") || strings.Contains(issue, "install it with 'devex plugin ")):
		return true
	case strings.HasPrefix(issue, "Recorded install channel cannot be resolved: ") &&
		strings.Contains(issue, "run 'devex "):
		return true
	case strings.Contains(issue, " is not installed; install it with 'devex plugin install "):
		return true
	default:
		return false
	}
}

// sanitizeTableText turns plugin or diagnostic text into one safe, redacted,
// bounded line before printing it in the status table.
func sanitizeTableText(text string, maxRunes int, redactText func(string) string) string {
	if text == "" {
		return ""
	}
	cleaned := ansiEscapePattern.ReplaceAllString(text, "")
	if idx := strings.IndexAny(cleaned, "\r\n\u2028\u2029"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	cleaned = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, cleaned)
	if redactText != nil {
		cleaned = redactText(cleaned)
	}
	cleaned = strings.TrimSpace(cleaned)
	if maxRunes <= 0 || utf8.RuneCountInString(cleaned) <= maxRunes {
		return cleaned
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(cleaned)
	return string(runes[:maxRunes-1]) + "…"
}

func padColumn(text string, width int) string {
	n := utf8.RuneCountInString(text)
	if n >= width {
		return text
	}
	return text + strings.Repeat(" ", width-n)
}

func outputTable(results []status.AppStatus, verbose bool) {
	if len(results) == 0 {
		fmt.Println("No applications found")
		return
	}

	// Colors
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	redactText := state.AuditRedactor(nil)

	nameWidth, statusWidth, methodWidth := 20, 15, 10
	cleanVersions := make([]string, len(results))
	for i, result := range results {
		nameWidth = max(nameWidth, utf8.RuneCountInString(result.Name)+1)
		statusWidth = max(statusWidth, utf8.RuneCountInString(result.Status)+1)
		methodWidth = max(methodWidth, utf8.RuneCountInString(result.InstallMethod)+1)
		cleanVersions[i] = sanitizeTableText(result.Version, 0, redactText)
	}

	// Cap the version column so the ISSUES column still fits within 80 columns.
	availableVersionCol := statusTableWidth - (nameWidth + 1 + statusWidth + 1 + 1 + methodWidth + 1 + minStatusTableIssuesWidth)
	versionCap := max(10, min(maxStatusTableVersionCol, availableVersionCol))
	versionWidth := 10
	for _, v := range cleanVersions {
		versionWidth = max(versionWidth, utf8.RuneCountInString(v)+1)
	}
	versionWidth = min(versionWidth, versionCap)

	// Header
	fmt.Printf("%s %s %s %s %s\n",
		padColumn("APPLICATION", nameWidth),
		padColumn("STATUS", statusWidth),
		padColumn("VERSION", versionWidth),
		padColumn("METHOD", methodWidth),
		"ISSUES",
	)
	sepWidth := max(statusTableWidth, nameWidth+1+statusWidth+1+versionWidth+1+methodWidth+1+len("ISSUES"))
	fmt.Println(strings.Repeat("─", sepWidth))

	for i, result := range results {
		statusColor := green
		switch result.Status {
		case "warning", "unknown":
			statusColor = yellow
		case "error", "not_installed":
			statusColor = red
		}

		issueCount := len(result.Issues)
		issueStr := ""
		if issueCount > 0 {
			issueStr = fmt.Sprintf("%d issue(s)", issueCount)
		}
		if result.RestartRequired {
			issueStr = "Restart Windows"
		}

		versionCell := sanitizeTableText(cleanVersions[i], versionWidth-1, nil)
		statusPadding := strings.Repeat(" ", max(0, statusWidth-utf8.RuneCountInString(result.Status)))
		fmt.Printf("%s %s%s %s %s %s\n",
			padColumn(result.Name, nameWidth),
			statusColor(result.Status),
			statusPadding,
			padColumn(versionCell, versionWidth),
			padColumn(result.InstallMethod, methodWidth),
			issueStr,
		)

		// Show details in verbose mode; issues that name a next step for the
		// user are shown either way, without repeating them in verbose mode.
		for _, issue := range result.Issues {
			if result.RestartRequired && issue == "Restart Windows to finish" {
				continue
			}
			if (verbose || needsUserAction(result, issue)) && !duplicatesDrift(result, issue) {
				if bullet := sanitizeTableText(issue, maxStatusTableBulletRunes, redactText); bullet != "" {
					fmt.Printf("  • %s\n", bullet)
				}
			}
		}

		for _, finding := range result.ConfigDrift {
			fmt.Printf("  • %s\n", finding.Detail)
		}

		// Show uninstall information in verbose mode
		if verbose && result.UninstallInfo != nil {
			info := result.UninstallInfo
			if info.HasBackup {
				fmt.Printf("  🔄 Backup available from %s\n", info.BackupDate.Format("2006-01-02 15:04"))
			}
			if len(info.RequiredBy) > 0 {
				fmt.Printf("  ⚠️  Required by: %s\n", strings.Join(info.RequiredBy, ", "))
			}
			if len(info.UninstallRisks) > 0 {
				fmt.Printf("  ⚠️  Uninstall risks: %s\n", strings.Join(info.UninstallRisks, "; "))
			}
			if !info.CanUninstall {
				fmt.Printf("  🚫 Uninstall not recommended\n")
			}
		}

		if verbose {
			fmt.Println()
		}
	}
}

func statusCommand(app *types.AppConfig) string {
	if app.StatusCommand != "" {
		return app.StatusCommand
	}
	return app.Name
}

func getAppVersion(ctx context.Context, app *types.AppConfig) string {
	// Version detection using direct command execution for security
	return getVersionDirect(ctx, statusCommand(app))
}

// getVersionDirect safely executes version commands without shell injection risk
func getVersionDirect(ctx context.Context, appName string) string {
	appNameLower := strings.ToLower(appName)

	// Map of app names to their actual command names and version extraction patterns
	type versionInfo struct {
		command   string
		args      []string
		extractor func(string) string
	}

	versionCommands := map[string]versionInfo{
		"git": {
			command: "git",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "git version 2.34.1"
				parts := strings.Fields(output)
				if len(parts) >= 3 && parts[0] == "git" && parts[1] == "version" {
					return parts[2]
				}
				return "unknown"
			},
		},
		"docker": {
			command: "docker",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "Docker version 20.10.17, build 100c701"
				if idx := strings.Index(output, "Docker version "); idx >= 0 {
					start := idx + len("Docker version ")
					if commaIdx := strings.Index(output[start:], ","); commaIdx > 0 {
						return output[start : start+commaIdx]
					}
				}
				return "unknown"
			},
		},
		"node": {
			command: "node",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "v16.17.0"
				output = strings.TrimSpace(output)
				if strings.HasPrefix(output, "v") {
					return output[1:]
				}
				return output
			},
		},
		"nodejs": {
			command: "node",
			args:    []string{"--version"},
			extractor: func(output string) string {
				output = strings.TrimSpace(output)
				if strings.HasPrefix(output, "v") {
					return output[1:]
				}
				return output
			},
		},
		"python": {
			command: "python",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "Python 3.9.7"
				parts := strings.Fields(output)
				if len(parts) >= 2 && parts[0] == "Python" {
					return parts[1]
				}
				return "unknown"
			},
		},
		"python3": {
			command: "python3",
			args:    []string{"--version"},
			extractor: func(output string) string {
				parts := strings.Fields(output)
				if len(parts) >= 2 && parts[0] == "Python" {
					return parts[1]
				}
				return "unknown"
			},
		},
		"go": {
			command: "go",
			args:    []string{"version"},
			extractor: func(output string) string {
				// Extract from "go version go1.19.1 linux/amd64"
				if idx := strings.Index(output, "go"); idx >= 0 {
					parts := strings.Fields(output[idx:])
					if len(parts) >= 3 && strings.HasPrefix(parts[2], "go") {
						return parts[2][2:] // Remove "go" prefix
					}
				}
				return "unknown"
			},
		},
		"rust": {
			command: "rustc",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "rustc 1.64.0 (a55dd71d5 2022-09-19)"
				parts := strings.Fields(output)
				if len(parts) >= 2 && parts[0] == "rustc" {
					return parts[1]
				}
				return "unknown"
			},
		},
		"java": {
			command: "java",
			args:    []string{"-version"},
			extractor: func(output string) string {
				// Java outputs to stderr, extract from 'openjdk version "11.0.16"'
				lines := strings.Split(output, "\n")
				for _, line := range lines {
					if strings.Contains(line, "version") {
						if start := strings.Index(line, `"`); start >= 0 {
							if end := strings.Index(line[start+1:], `"`); end > 0 {
								return line[start+1 : start+1+end]
							}
						}
					}
				}
				return "unknown"
			},
		},
		"php": {
			command: "php",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "PHP 8.1.2 (cli) (built: ..."
				lines := strings.Split(output, "\n")
				if len(lines) > 0 {
					parts := strings.Fields(lines[0])
					if len(parts) >= 2 && parts[0] == "PHP" {
						return parts[1]
					}
				}
				return "unknown"
			},
		},
		"mysql": {
			command: "mysql",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "mysql  Ver 8.0.30 for Linux on x86_64"
				if idx := strings.Index(output, "Ver "); idx >= 0 {
					start := idx + 4
					parts := strings.Fields(output[start:])
					if len(parts) > 0 {
						return parts[0]
					}
				}
				return "unknown"
			},
		},
		"postgresql": {
			command: "psql",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "psql (PostgreSQL) 14.5"
				if idx := strings.Index(output, "PostgreSQL"); idx >= 0 {
					parts := strings.Fields(output[idx:])
					if len(parts) >= 2 {
						return strings.TrimSuffix(parts[1], ")")
					}
				}
				return "unknown"
			},
		},
		"redis": {
			command: "redis-server",
			args:    []string{"--version"},
			extractor: func(output string) string {
				// Extract from "Redis server v=7.0.4 sha=00000000:0"
				if idx := strings.Index(output, "v="); idx >= 0 {
					start := idx + 2
					parts := strings.Fields(output[start:])
					if len(parts) > 0 {
						return parts[0]
					}
				}
				return "unknown"
			},
		},
		"nginx": {
			command: "nginx",
			args:    []string{"-v"},
			extractor: func(output string) string {
				// nginx outputs to stderr: "nginx version: nginx/1.22.0"
				if idx := strings.Index(output, "nginx/"); idx >= 0 {
					start := idx + 6
					parts := strings.Fields(output[start:])
					if len(parts) > 0 {
						return parts[0]
					}
				}
				return "unknown"
			},
		},
		"apache2": {
			command: "apache2",
			args:    []string{"-v"},
			extractor: func(output string) string {
				// Extract from "Server version: Apache/2.4.54 (Ubuntu)"
				lines := strings.Split(output, "\n")
				for _, line := range lines {
					if idx := strings.Index(line, "Apache/"); idx >= 0 {
						start := idx + 7
						parts := strings.Fields(line[start:])
						if len(parts) > 0 {
							return parts[0]
						}
					}
				}
				return "unknown"
			},
		},
	}

	// Try known command patterns first
	if info, ok := versionCommands[appNameLower]; ok {
		info.command = status.ServerCommand(info.command)
		cmd := exec.CommandContext(ctx, info.command, info.args...)
		output, err := cmd.CombinedOutput() // Use CombinedOutput to capture stderr too
		if err == nil {
			version := info.extractor(string(output))
			if version != "unknown" && version != "" {
				return version
			}
		}
	}

	// Generic fallback: try common version flags directly
	// First, check if the command exists
	appName = status.ServerCommand(appName)
	if _, err := exec.LookPath(appName); err != nil {
		return "unknown"
	}

	// Try --version flag
	cmd := exec.CommandContext(ctx, appName, "--version")
	if output, err := cmd.CombinedOutput(); err == nil {
		version := extractGenericVersion(string(output))
		if version != "" {
			return version
		}
	}

	// Try -v flag
	cmd = exec.CommandContext(ctx, appName, "-v")
	if output, err := cmd.CombinedOutput(); err == nil {
		version := extractGenericVersion(string(output))
		if version != "" {
			return version
		}
	}

	// Try -version flag
	cmd = exec.CommandContext(ctx, appName, "-version")
	if output, err := cmd.CombinedOutput(); err == nil {
		version := extractGenericVersion(string(output))
		if version != "" {
			return version
		}
	}

	return "unknown"
}

// GetAppVersionForTesting is exported for testing purposes only
func GetAppVersionForTesting(ctx context.Context, app *types.AppConfig) string {
	return getAppVersion(ctx, app)
}

// extractGenericVersion attempts to extract a version number from generic output
func extractGenericVersion(output string) string {
	// wsl.exe writes UTF-16, which is ASCII with a zero byte after each character.
	// btop prints its version in bold.
	output = strings.TrimSpace(ansi.Strip(strings.ReplaceAll(output, "\x00", "")))
	if output == "" {
		return ""
	}

	// Look for common version patterns
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		// Look for patterns like "1.2.3" or "v1.2.3"
		parts := strings.Fields(line)
		for _, part := range parts {
			// Remove 'v' prefix if present
			part = strings.TrimPrefix(part, "v")
			part = strings.TrimPrefix(part, "V")

			// Check if it looks like a version number (contains dots and numbers)
			if strings.Contains(part, ".") {
				// Basic version pattern check
				hasDigit := false
				for _, ch := range part {
					if ch >= '0' && ch <= '9' {
						hasDigit = true
						break
					}
				}
				if hasDigit {
					// Clean up common suffixes
					if idx := strings.IndexAny(part, ",;()[]{}'\""); idx > 0 {
						part = part[:idx]
					}
					return part
				}
			}
		}
	}

	return ""
}

// checkDependencies looks each dependency up and probes it exactly as
// `devex status --app <dependency>` does, so a tracked one is checked through
// the channel it was installed with. A check that fails is reported as an
// error, never as a missing dependency. Docker is also met by an engine that
// works but isn't from the packages DevEx installs, such as docker.io.
func checkDependencies(ctx context.Context, deps []string, repo types.Repository, settings config.CrossPlatformSettings) []status.DependencyStatus {
	depStatuses := make([]status.DependencyStatus, 0, len(deps))

	for _, dep := range deps {
		if homebrew.IsApp(dep) && homebrew.Present() {
			continue // every Homebrew app needs it, so only a missing one is news
		}
		depStatus := status.DependencyStatus{Name: dep, Status: "not_installed"}

		var engineErr error
		if normalizeInstallLookup(dep) == "docker" {
			var works bool
			if works, engineErr = status.DockerEngineWorks(ctx); works {
				depStatus.Installed, depStatus.Status = true, "installed"
				depStatus.Version = getVersionDirect(ctx, "docker")
				depStatuses = append(depStatuses, depStatus)
				continue
			}
		}

		// The result only holds the category of a failed probe.
		var probeErr error
		var probed types.AppConfig
		probe := func(ctx context.Context, app types.AppConfig) (installed bool, err error) {
			probed = app
			installed, depStatus.Version, probeErr = statusProbeWithVersion(ctx, app)
			return installed, probeErr
		}
		results, err := agentapi.Status(ctx, settings, repo, agentapi.StatusRequest{Names: []string{dep}}, probe)
		switch {
		case len(results) == 0 && agentapi.APIError(err).Category == "not_found":
			// Not an application: check for a system command.
			depStatus.Installed = checkInPath(dep)
		case len(results) == 0:
			depStatus.Status = "error"
			depStatus.Error = err.Error()
		case results[0].Status == "error":
			depStatus.Status = "error"
			depStatus.Error = probeErr.Error()
		case results[0].Status == "unknown":
			depStatus.Status = "unknown"
		case results[0].Installed:
			depStatus.Installed = true
			if depStatus.Version == "" {
				depStatus.Version = getAppVersion(ctx, &probed)
			}
		}
		if depStatus.Installed {
			depStatus.Status = "installed"
		} else if engineErr != nil && depStatus.Status == "not_installed" {
			depStatus.Status = "error"
			depStatus.Error = engineErr.Error()
		}

		depStatuses = append(depStatuses, depStatus)
	}

	return depStatuses
}

func checkInPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func shouldBeInPath(app *types.AppConfig) bool {
	// Apps that should typically be in PATH
	pathApps := []string{
		"git", "docker", "node", "nodejs", "python", "python3",
		"go", "rust", "cargo", "java", "ruby", "php", "composer",
		"kubectl", "helm", "terraform", "ansible", "vagrant",
	}

	appNameLower := strings.ToLower(app.Name)
	for _, pathApp := range pathApps {
		if appNameLower == pathApp {
			return true
		}
	}

	return false
}

// getAppServices returns the systemd units app may run as. Distributions name
// some of them differently, so a host need not have them all.
func getAppServices(app *types.AppConfig) []string {
	if status.InContainer(app) {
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

// checkServices returns the status of each of services the host has, once per
// unit when several names are aliases for it.
func checkServices(ctx context.Context, services []string) []status.ServiceStatus {
	p := platform.DetectPlatform()
	if p.OS == "linux" && !checkInPath("systemctl") {
		return nil // a host without systemd has no units
	}
	seen := map[string]bool{}
	svcStatuses := make([]status.ServiceStatus, 0, len(services))

	for _, service := range services {
		svcStatus := status.ServiceStatus{
			Name:   service,
			Active: false,
			Status: "unknown",
		}

		if p.OS == "linux" {
			unit := systemdUnit(ctx, service)
			switch {
			case unit["ActiveState"] == "active":
				svcStatus.Active = true
				svcStatus.Status = "active"
			case unit["ActiveState"] == "":
				svcStatus.Status = "error"
			case unit["LoadState"] == "not-found", unit["LoadState"] == "masked":
				// Removing a Debian package leaves its unit masked.
				continue
			default:
				svcStatus.Status = "inactive"
			}
			if id := unit["Id"]; id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
				if slices.Contains(services, id) {
					svcStatus.Name = id // the journal files entries under this name
				}
			}
		}

		svcStatuses = append(svcStatuses, svcStatus)
	}

	return svcStatuses
}

// systemdUnit returns the identity and state systemd reports for a unit. It is
// empty when systemd cannot be reached; a unit the host does not have is
// reported with the load state "not-found".
func systemdUnit(ctx context.Context, name string) map[string]string {
	output, _ := exec.CommandContext(ctx, "systemctl", "show", "--property=Id,LoadState,ActiveState", "--", name).Output()
	unit := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			unit[key] = value
		}
	}
	return unit
}

func isServiceCritical(app *types.AppConfig, serviceName string) bool {
	criticalServices := map[string][]string{
		"docker": {"docker.service"},
		"mysql":  {"mysql.service", "mysqld.service"},
		"redis":  {"redis.service", "redis-server.service"},
	}

	if services, ok := criticalServices[strings.ToLower(app.Name)]; ok {
		for _, critical := range services {
			if serviceName == critical {
				return true
			}
		}
	}

	return false
}

func checkAppConfiguration(ctx context.Context, app *types.AppConfig) bool {
	if status.InContainer(app) {
		return true
	}
	switch strings.ToLower(app.Name) {
	case "docker":
		// Check if Docker daemon is accessible
		cmd := exec.CommandContext(ctx, "docker", "info")
		return cmd.Run() == nil

	case "git":
		return status.RunHealthCheck(ctx, app) == "healthy"

	case "node", "nodejs":
		// Check if npm is accessible
		cmd := exec.CommandContext(ctx, "npm", "--version")
		return cmd.Run() == nil

	default:
		return true
	}
}

func checkAppPermissions(ctx context.Context, app *types.AppConfig) []string {
	var issues []string
	if status.InContainer(app) {
		return issues
	}

	switch strings.ToLower(app.Name) {
	case "docker":
		if runtime.GOOS != "linux" {
			return issues
		}
		if identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil); err == nil && identity.UID == "0" {
			return issues
		}
		// Check if user is in docker group; under sudo, that's the invoking user
		var output bytes.Buffer
		if err := homeowner.Run(ctx, homeowner.Command{Name: "groups"}, sdk.OperationIO{Stdout: &output}); err != nil {
			issues = append(issues, fmt.Sprintf("Failed to check user groups: %v", err))
			return issues
		}

		if !slices.Contains(strings.Fields(output.String()), "docker") {
			issues = append(issues, "User not in docker group - requires 'sudo usermod -aG docker $USER'")
		}

	case "git":
		if runtime.GOOS == "windows" {
			return issues
		}
		// Check SSH key permissions if they exist
		homeDir, _ := utils.GetHomeDir()
		sshDir := filepath.Join(homeDir, ".ssh")
		if stat, err := os.Stat(sshDir); err == nil {
			if stat.Mode().Perm() != 0700 {
				issues = append(issues, "SSH directory permissions incorrect (should be 700)")
			}

			// Check private key permissions
			keyFiles := []string{"id_rsa", "id_ed25519", "id_ecdsa"}
			for _, keyFile := range keyFiles {
				keyPath := filepath.Join(sshDir, keyFile)
				if stat, err := os.Stat(keyPath); err == nil {
					if stat.Mode().Perm() != 0600 {
						issues = append(issues, fmt.Sprintf("SSH key %s permissions incorrect (should be 600)", keyFile))
					}
				}
			}
		}
	}

	return issues
}

func containsCriticalIssue(issues []string) bool {
	for _, issue := range issues {
		if strings.HasPrefix(issue, failedDependencyIssue) || strings.HasPrefix(issue, failedServiceIssue) {
			return true
		}
		if status.CouldNotCheck(issue) {
			continue
		}
		if strings.Contains(issue, "not running") ||
			strings.Contains(issue, "not accessible") ||
			strings.Contains(issue, "Missing dependency") {
			return true
		}
	}
	return false
}

// attemptFixes repairs the issues it knows how to and reports progress on
// progress, which must not be stdout: that carries the results.
func attemptFixes(ctx context.Context, progress io.Writer, app *types.AppConfig, appStatus *status.AppStatus) {
	dryRun := dryRunRequested()
	if !dryRun {
		fmt.Fprintf(progress, "🔧 Attempting to fix issues for %s...\n", app.Name)
	}
	started := false

	// Attempt to fix common issues
	for _, issue := range appStatus.Issues {
		switch {
		case strings.Contains(issue, "Service not running"):
			// Try to start the service, unless an alternative to it just started
			if started {
				continue
			}
			p := platform.DetectPlatform()
			if p.OS == "linux" {
				serviceName := extractServiceName(issue)
				if serviceName != "" && dryRun {
					started = true
					fmt.Fprintf(progress, "  Would start service: %s\n", serviceName)
				} else if serviceName != "" {
					fmt.Fprintf(progress, "  Attempting to start service: %s\n", serviceName)
					if err := runPrivilegedStatusCommand(ctx, exec.CommandContext(ctx, "/usr/bin/systemctl", "start", serviceName)); err == nil {
						started = true
						fmt.Fprintf(progress, "  ✓ Started service: %s\n", serviceName)
					} else {
						fmt.Fprintf(progress, "  ❌ Failed to start service: %s (%v)\n", serviceName, err)
					}
				}
			}
		case runtime.GOOS == "windows" && strings.EqualFold(app.Name, "docker") && (strings.Contains(issue, "Configuration validation failed") || issue == string(dockerdesktop.Denied)):
			fmt.Fprintf(progress, "  To fix Docker on Windows: %s\n", windowsDockerFixAdvice())
		case strings.Contains(issue, "User not in docker group") && dryRun:
			fmt.Fprintf(progress, "  Would add user to docker group\n")
		case strings.Contains(issue, "User not in docker group"):
			fmt.Fprintf(progress, "  Attempting to add user to docker group...\n")
			if err := addUserToDockerGroup(ctx); err == nil {
				fmt.Fprintf(progress, "  ✓ Added user to docker group (logout and login to apply)\n")
			} else {
				fmt.Fprintf(progress, "  ❌ Failed to add user to docker group: %v\n", err)
			}
		}
	}
}

func windowsDockerFixAdvice() string {
	user := "<user>"
	if identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil); err == nil && identity.Username != "" {
		user = identity.Username
	} else if envUser := os.Getenv("USERNAME"); envUser != "" {
		user = envUser
	}
	if strings.ContainsAny(user, " \t") {
		user = fmt.Sprintf("%q", user)
	}
	return fmt.Sprintf("start Docker Desktop; if Windows denies access, run `net localgroup docker-users %s /add` in a terminal opened with Run as administrator, then sign out and in", user)
}

func runPrivilegedStatusCommand(ctx context.Context, cmd *exec.Cmd) error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("%w (for Docker, %s)", utils.ErrWindowsSudoUnsupported, windowsDockerFixAdvice())
	}
	name := filepath.Base(cmd.Path)
	if sdk.NewPrivilegeResolver().Elevated {
		cmd.Path, cmd.Err = exec.LookPath(status.ServerCommand(name))
		return cmd.Run()
	}
	sudoArgs := append([]string{name}, cmd.Args[1:]...)
	sudoCmd := exec.CommandContext(ctx, "/usr/bin/sudo", sudoArgs...)
	sudoCmd.Path, sudoCmd.Err = exec.LookPath("sudo")
	return sudoCmd.Run()
}

// addUserToDockerGroup adds the user running DevEx, or the one behind sudo.
func addUserToDockerGroup(ctx context.Context) error {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return err
	}
	return runPrivilegedStatusCommand(ctx, exec.CommandContext(ctx, "/usr/sbin/usermod", "-aG", "docker", identity.Username))
}

func extractServiceName(issue string) string {
	// Extract service name from issue string
	parts := strings.Split(issue, ":")
	if len(parts) >= 2 {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

func collectUninstallInfo(app *types.AppConfig, services []status.ServiceStatus) *status.UninstallInfo {
	info := &status.UninstallInfo{
		CanUninstall: true, // Most apps can be uninstalled
	}

	// Create temporary mock repository for dependency checking
	// In a real implementation, this would use the actual repository
	mockRepo := &mockRepositoryForStatus{}

	// Check for backup availability
	bm := NewBackupManager(mockRepo)
	backups, err := bm.ListBackups()
	if err == nil {
		for _, backup := range backups {
			if backup.AppName == app.Name && backup.damaged == nil {
				info.HasBackup = true
				info.BackupDate = &backup.CreatedAt
				info.BackupPath = backup.BackupPath
				break
			}
		}
	}

	// Check dependency information
	dm := NewDependencyManager(mockRepo)

	// Check if this is a system package that shouldn't be uninstalled
	if app.InstallMethod != types.InstallMethodConfig && dm.IsSystemPackage(app.Name) {
		info.CanUninstall = false
		info.UninstallRisks = append(info.UninstallRisks, "Critical system package - uninstall not recommended")
	}

	// Note: Dependency analysis requires actual package manager queries
	// For status display, we provide basic information only
	// Full dependency analysis is performed during actual uninstall operations

	// Add service-related risks
	if len(services) > 0 {
		info.UninstallRisks = append(info.UninstallRisks, fmt.Sprintf("Will stop %d system service(s)", len(services)))
	}

	return info
}

// mockRepositoryForStatus is a minimal mock for status checking
type mockRepositoryForStatus struct{}

func (m *mockRepositoryForStatus) ListApps() ([]types.AppConfig, error) { return nil, nil }
func (m *mockRepositoryForStatus) SaveApp(app types.AppConfig) error    { return nil }
func (m *mockRepositoryForStatus) Set(key, value string) error          { return nil }
func (m *mockRepositoryForStatus) Get(key string) (string, error)       { return "", fmt.Errorf("not found") }
func (m *mockRepositoryForStatus) DeleteApp(name string) error          { return nil }
func (m *mockRepositoryForStatus) AddApp(name string) error             { return nil }
func (m *mockRepositoryForStatus) GetApp(name string) (*types.AppConfig, error) {
	return nil, fmt.Errorf("not found")
}
func (m *mockRepositoryForStatus) GetAll() (map[string]string, error) { return nil, nil }
