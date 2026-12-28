package setup

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// createAutomatedSetupModel creates a SetupModel with default selections for automated setup
func createAutomatedSetupModel(repo types.Repository, settings config.CrossPlatformSettings) (*SetupModel, error) {
	// Get plugin timeout from environment or use default
	pluginTimeout := getPluginTimeout()

	shells := SupportedShells
	defaultShellIdx := GetDefaultShellIndex(shells)
	if shell := viper.GetString("setup.shell"); shell != "" {
		defaultShellIdx = -1
		for i, supported := range shells {
			if shell == supported {
				defaultShellIdx = i
				break
			}
		}
		if defaultShellIdx < 0 {
			return nil, fmt.Errorf("unsupported setup shell %q: set --shell or setup.shell to one of %s", shell, strings.Join(shells, ", "))
		}
	}

	// Plan defaults for the same platform the exclusions are validated against.
	detectedPlatform := platform.DetectPlatform()
	excludedDefaults, err := configuredDefaultExclusions(settings, detectedPlatform)
	if err != nil {
		return nil, err
	}
	aiAgentApps := getAvailableAIAgentApps(settings, detectedPlatform)
	selectedAIAgents, aiAgentPreset, err := configuredAIAgentSelection(settings, detectedPlatform)
	if err != nil {
		return nil, err
	}
	languageChoices, databaseChoices := defaultFlowChoices(settings, detectedPlatform)

	return &SetupModel{
		step:          0,
		cursor:        0,
		shellSwitched: false,

		// System information
		system: SystemInfo{
			shells:           shells,
			languages:        languageChoices.labels,
			languageNames:    languageChoices.names,
			detectedPlatform: detectedPlatform,
			databases:        databaseChoices.labels,
			databaseNames:    databaseChoices.names,
			desktopApps:      []string{},
			aiAgentApps:      aiAgentApps,
			themes:           []string{},
			hasDesktop:       false,
		},

		// User selections
		selections: UISelections{
			stack:            configuredStack(),
			skipDefaultApps:  viper.GetBool("no-defaults"),
			excludedDefaults: excludedDefaults,
			selectedShell:    defaultShellIdx,
			// The setup flow's defaults (config/setup.yaml).
			selectedLangs:    languageChoices.defaultSelection(),
			selectedDBs:      databaseChoices.defaultSelection(),
			selectedApps:     make(map[int]bool), // No desktop apps for automated setup
			selectedAIAgents: selectedAIAgents,
			selectedChannels: make(map[string]string),
			aiAgentPreset:    aiAgentPreset,
			selectedTheme:    0,
			ohMyZsh:          configuredOhMyZsh(viper.GetBool("setup.oh_my_zsh.enabled")),
		},

		// Git configuration
		git: GitConfiguration{
			// Will be populated during setup
		},

		// Installation state
		installation: InstallationState{
			installing:    false,
			installStatus: "",
			progress:      0,
			installErrors: make([]string, 0, MaxErrorMessages),
			hasErrors:     false,
		},

		// Plugin state
		plugins: PluginState{
			requiredPlugins:   []string{},
			pluginsInstalling: 0,
			pluginsInstalled:  0,
			confirmPlugins:    false,
			timeout:           pluginTimeout,
		},

		// External dependencies
		repo:     repo,
		settings: settings,
	}, nil
}

func (m *SetupModel) loadAutomatedGitIdentity(ctx context.Context) {
	m.git.automated = true
	m.loadGitIdentity(ctx)
	// Automated inputs only fill missing fields; existing identity always wins.
	if m.git.gitFullName == "" {
		m.git.gitFullName = strings.TrimSpace(viper.GetString("setup.git.name"))
	}
	if m.git.gitEmail == "" {
		m.git.gitEmail = strings.TrimSpace(viper.GetString("setup.git.email"))
	}
	m.fillGitDefaults()
}

// printAutomatedSetupPlan displays the planned installation to the user
func printAutomatedSetupPlan(model *SetupModel) {
	fmt.Println("🚀 Starting automated DevEx setup...")
	fmt.Println(model.renderInstallPlan())
}

// printAutomatedSetupCompletion displays the completion message and next steps
func printAutomatedSetupCompletion(model *SetupModel) {
	selectedShell := model.getSelectedShell()

	switch {
	case model.installation.hasInstallErrors():
		fmt.Printf("\n⚠️  Automated setup completed with %d errors:\n", len(model.installation.getErrors()))
		for _, issue := range model.installation.getErrors() {
			fmt.Printf("  • %s\n", issue)
		}
	case len(model.installation.deferredApps) > 0:
		fmt.Println("Setup needs another terminal.")
	default:
		fmt.Printf("\n🎉 Automated setup complete!\n")
	}
	fmt.Printf("\n%s", model.renderChangeInventory())
	if agentSummary := model.renderAIAgentsSummary(); agentSummary != "" {
		fmt.Printf("\n%s", agentSummary)
	}

	switch {
	case model.installation.hasInstallErrors():
		fmt.Printf("\nReview the issues above and retry shell configuration.\n")
	case model.shellSwitched:
		fmt.Printf("\nYour shell has been switched to %s. Please restart your terminal\n", selectedShell)
		fmt.Printf("or run 'exec %s' to start using your new environment.\n", selectedShell)
	default:
		fmt.Printf("\nYour environment is configured for %s.\n", selectedShell)
	}

	if hints := model.renderSetupHints(); hints != "" {
		fmt.Printf("\n%s", hints)
	}

	if logFile := log.GetLogFile(); logFile != "" {
		fmt.Printf("\n📋 Installation logs: %s\n", logFile)
		fmt.Printf("   (Submit this file for debugging if you encounter issues)\n")
	}
}

// IsInteractiveMode is retained for callers of the setup package.
func IsInteractiveMode() bool {
	return interaction.IsInteractiveMode() && (configuredStack().Roles["vcs-host"] == "" || hostTerminal(context.Background()))
}

// RunAutomatedSetup runs a non-interactive setup with sensible defaults
func RunAutomatedSetup(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings) (result error) {
	log.Info("Running automated setup with default selections")

	// Create a minimal setup model with default selections for automation
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return err
	}

	model.loadAutomatedGitIdentity(ctx)

	if viper.GetBool("dry-run") {
		model.ctx = ctx
		model.system.detectedPlatform = platform.DetectPlatform()
		model.system.hasDesktop = true
		// Construction in offline mode only discovers installed plugins. Do not
		// initialize, prepare directories, or download plugins for a preview.
		model.pluginBootstrap, _ = bootstrap.NewPluginBootstrap(true)
		model.refreshDesktopPreview(ctx)
	}

	// Convert default selections to CrossPlatformApp objects and validate
	// channel selection / refuse channel switches before installed-state skip checks.
	plan := model.installPlan()
	if err := joinPlanChannelErrors(plan); err != nil {
		return err
	}
	apps := planApps(plan)

	log.Info("Automated setup will install apps:", "appCount", len(apps), "shell", model.getSelectedShell(), "languages", model.getSelectedLanguages(), "databases", model.getSelectedDatabases())
	// Apps whose DevEx lifecycle is unfinished run it again, so failed hooks are retried.
	model.selections.alreadyInstalled = skippableInstalledApps(ctx, repo, apps)
	initializePlugins := func() {
		if err := initializeAutomatedPlugins(ctx, model); err != nil {
			log.Warn("Plugin initialization failed", "error", err)
			model.installation.addError(fmt.Sprintf("Plugin setup: %v", err))
		}
	}
	terminal := tui.TerminalPlan{Ready: apps}
	if splitsByTerminal {
		// The plugins say which terminal each app needs, so they load before the plan.
		if !viper.GetBool("dry-run") {
			initializePlugins()
		}
		var manager *sdk.ExecutableManager
		if model.pluginBootstrap != nil {
			manager = model.pluginBootstrap.GetManager()
		}
		terminal = planTerminalInstalls(ctx, apps, repo, manager, viper.GetBool("dry-run"))
		for _, name := range terminal.Present {
			model.selections.alreadyInstalled[name] = true
			if !viper.GetBool("dry-run") {
				model.installation.outcomeRecorder().Record(name, tui.OutcomeSkipped, nil)
			}
		}
		model.installation.deferredApps = terminal.DeferredApps()
	}
	// Policy refuses new installs only, so it runs once every installed app is
	// known, and before any follow-up command is printed.
	if viper.GetBool("dry-run") {
		if err := checkDryRunOrgPolicy(ctx, apps, model.selections.alreadyInstalled, settings); err != nil {
			return err
		}
	}
	defer func() { result = terminal.Report(os.Stdout, result) }()
	apps = terminal.Ready
	model.refreshPluginPreviews(ctx, plan)

	// Display the planned installation to the user
	printAutomatedSetupPlan(model)
	if viper.GetBool("dry-run") {
		return nil
	}

	ctx = shellrc.WithShell(ctx, model.getSelectedShell())
	if err := tui.AuthorizeInstallation(ctx, pendingApps(apps, model.selections.alreadyInstalled), false); err != nil {
		return err
	}

	// The root command defers plugin initialization to setup, and the automated
	// flow has no plugin step, so register the plugin installers before
	// installing. Finalization reuses the same bootstrap.
	if !splitsByTerminal {
		initializePlugins()
	}
	// The plugins are ready only now, so this is where an unattended run
	// first asks tool-shell whether the Oh My Zsh choice can be applied.
	if err := model.preflightOhMyZsh(ctx); err != nil {
		return fmt.Errorf("oh-my-zsh setup: %w", err)
	}
	if preview := model.renderOhMyZshPreview(); preview != "" {
		// The plan above was printed before plugins were ready.
		fmt.Print("Oh My Zsh, as previewed by the plugin:\n" + preview)
	}
	// Use the regular installer system for non-interactive mode
	model.beginSystemUndo()
	errors, err := installAutomatedApps(ctx, apps, model.selections.alreadyInstalled, model.installation.outcomeRecorder(), settings, repo)
	if err != nil {
		return err
	}

	for _, failure := range errors {
		model.installation.addError(failure)
	}

	// Handle shell configuration and switching
	if err := model.finalizeSetup(ctx); err != nil {
		log.Warn("Shell setup had issues", "error", err)
		model.installation.addError(fmt.Sprintf("Setup finalization: %v", err))
		fmt.Printf("⚠️  Shell setup issues: %v\n", err)
	}

	model.finishSystemUndo()

	// Display completion message and next steps
	printAutomatedSetupCompletion(model)
	model.logCompletion()

	return model.CompletionError()
}

// planTerminalInstalls splits the apps by terminal; tests replace it.
var planTerminalInstalls = tui.PlanTerminalInstalls

// splitsByTerminal is whether apps may need different terminals on this OS;
// tests replace it.
var splitsByTerminal = runtime.GOOS == "windows"

// initializeAutomatedPlugins bootstraps plugins and registers their installers
// for automated setup; tests replace it.
var initializeAutomatedPlugins = func(ctx context.Context, model *SetupModel) error {
	_, err := model.initializePlugins(ctx)
	return err
}

// firstFailed returns the first of deps that failed, or "".
func firstFailed(deps []string, failed map[string]bool) string {
	for _, dep := range deps {
		if failed[dep] {
			return dep
		}
	}
	return ""
}

// installAutomatedApp installs one app after the batch; tests replace it.
var installAutomatedApp = installers.InstallCrossPlatformApp

// installAutomatedApps installs the planned apps with the TUI's shared package
// batch, then runs each app's own lifecycle. It returns per-app failures and
// stops only for cancellation or lost sudo authorization.
func installAutomatedApps(ctx context.Context, apps []types.CrossPlatformApp, alreadyInstalled map[string]bool, outcomes *tui.OutcomeRecorder, settings config.CrossPlatformSettings, repo types.Repository) ([]string, error) {
	if err := channels.CheckRefusedChannelSwitches(repo, apps); err != nil {
		return nil, err
	}
	var pending []types.CrossPlatformApp
	for _, app := range apps {
		if !alreadyInstalled[app.Name] {
			pending = append(pending, app)
		}
	}
	batch, batchErr := preparePackageBatch(ctx, pending, repo, settings)
	if batchErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Each app reports its own failure when it installs on its own.
		log.Warn("Batch package preparation failed; installing apps one at a time", "error", batchErr)
	}
	var failures []string
	// Apps run in plan order (prerequisites first); an app whose in-run
	// prerequisite failed is not installed.
	inRunDeps := tui.InRunDependencies(apps)
	failed := make(map[string]bool)
	fail := func(name string, err error, format string) {
		failed[name] = true
		outcomes.Record(name, tui.OutcomeFailed, err)
		failures = append(failures, fmt.Sprintf(format, name, err))
	}
	for _, app := range apps {
		if alreadyInstalled[app.Name] || batch.Preinstalled[app.Name] {
			outcomes.Record(app.Name, tui.OutcomeSkipped, nil)
			continue
		}
		if err := batch.BatchErrors[app.Name]; err != nil {
			fail(app.Name, err, "failed to install %s: %v")
			continue
		}
		if dep := firstFailed(inRunDeps[app.Name], failed); dep != "" {
			fail(app.Name, fmt.Errorf("dependency %s failed", dep), "failed to install %s: %v")
			continue
		}
		if err := tui.AuthorizeInstallation(ctx, []types.CrossPlatformApp{app}, false); err != nil {
			return nil, err
		}
		appCtx := ctx
		if batch.BatchInstalled[app.Name] {
			appCtx = installers.WithPackagesInstalled(appCtx, app.Name)
		}
		for provider := range batch.RefreshedProviders {
			appCtx = installers.WithProviderListsRefreshed(appCtx, provider)
		}
		settleLifecycle := tui.StartLifecycle(repo, app.Name)
		err := installAutomatedApp(appCtx, app, settings, repo)
		settleLifecycle(err)
		if err != nil {
			if authErr := tui.AuthorizeInstallation(ctx, []types.CrossPlatformApp{app}, false); authErr != nil {
				return nil, authErr
			}
			fail(app.Name, err, "failed to install %s: %v")
			continue
		}
		if err := inventory.RegisterInstalled(appCtx, repo, app, func(recErr error) {
			log.Warn("Could not record the installed version", "app", app.Name, "error", recErr)
		}); err != nil {
			fail(app.Name, err, "failed to register %s: %v")
			continue
		}
		if err := tui.RecordLifecycle(repo, app.Name, true); err != nil {
			log.Warn("Could not record install state", "app", app.Name, "error", err)
		}
		outcomes.Record(app.Name, tui.OutcomeInstalled, nil)
	}
	return failures, nil
}

// ConfigureAutomatedGit applies requested Git identity after an explicit application
// list, which otherwise uses the plain install flow without shell configuration.
func ConfigureAutomatedGit(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings) error {
	identity := strings.TrimSpace(viper.GetString("setup.git.name")) != "" || strings.TrimSpace(viper.GetString("setup.git.email")) != ""
	host := configuredStack().Roles["vcs-host"] != ""
	if !host && (!identity || viper.GetBool("dry-run")) {
		return nil
	}
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return err
	}
	model.git.automated = true
	var apps []types.CrossPlatformApp
	if host {
		apps, err = model.gitHostPrerequisiteApps()
		if err != nil {
			return err
		}
		if viper.GetBool("dry-run") {
			installed := skippableInstalledApps(ctx, repo, apps)
			if err := checkDryRunOrgPolicy(ctx, apps, installed, settings); err != nil {
				return err
			}
		}
		for _, app := range apps {
			fmt.Println("Required by vcs-host:", app.Name)
		}
		fmt.Print(model.hostPreview())
		if viper.GetBool("dry-run") {
			return nil
		}
		defer model.printHostResults(os.Stdout)
	}
	if identity {
		model.loadAutomatedGitIdentity(ctx)
		identity = (model.git.gitFullName != "" || model.git.gitEmail != "") && !model.gitIdentityUnchanged()
	}
	if !identity && !host {
		return nil
	}
	pluginBootstrap, err := model.initializePlugins(ctx)
	if err == nil && len(apps) > 0 {
		installed := tui.SkippableInstalledApps(repo, apps, installedAppsCheck(ctx, apps))
		var failures []string
		failures, err = installAutomatedApps(ctx, apps, installed, model.installation.outcomeRecorder(), settings, repo)
		if err == nil && len(failures) > 0 {
			err = fmt.Errorf("vcs-host prerequisites: %s", strings.Join(failures, ", "))
		}
	}
	if err == nil {
		if identity {
			err = model.handleGitConfiguration(ctx, pluginBootstrap)
		} else {
			err = model.configureVCSHost(ctx, pluginBootstrap)
		}
		model.finishSystemUndo()
	}
	if err != nil {
		model.installation.addError(fmt.Sprintf("Git configuration: %v", err))
		model.logCompletion()
		return model.CompletionError()
	}
	return nil
}

// gitHostPrerequisiteApps returns the Git host's prerequisites when setup
// installs an explicit application list. The model's default selections aren't
// installed then, so --channel must not reach the prerequisites through them.
func (m *SetupModel) gitHostPrerequisiteApps() ([]types.CrossPlatformApp, error) {
	host := &SetupModel{repo: m.repo, settings: m.settings, system: m.system}
	host.selections.stack = m.selections.stack
	host.selections.skipDefaultApps = true
	plan := host.resolvePlanDependencies(host.hostRequirements(map[string]bool{}))
	if err := joinPlanChannelErrors(plan); err != nil {
		return nil, err
	}
	return planApps(plan), nil
}

func pendingApps(apps []types.CrossPlatformApp, alreadyInstalled map[string]bool) []types.CrossPlatformApp {
	var pending []types.CrossPlatformApp
	for _, app := range apps {
		if !alreadyInstalled[app.Name] {
			pending = append(pending, app)
		}
	}
	return pending
}

// PendingGitHostApps returns the prerequisites for the configured vcs-host
// that are not already installed, without printing anything.
func PendingGitHostApps(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, error) {
	if configuredStack().Roles["vcs-host"] == "" {
		return nil, nil
	}
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return nil, err
	}
	apps, err := model.gitHostPrerequisiteApps()
	if err != nil {
		return nil, err
	}
	installed := skippableInstalledApps(ctx, repo, apps)
	return pendingApps(apps, installed), nil
}

// skippableInstalledApps asks any provider plugins already on disk which apps
// are installed without downloading anything, then restores the previous
// bootstrap so temporary plugin registrations do not leak out.
func skippableInstalledApps(ctx context.Context, repo types.Repository, apps []types.CrossPlatformApp) map[string]bool {
	restore := useInstalledPlugins(ctx)
	defer restore()
	return tui.SkippableInstalledApps(repo, apps, installedAppsCheck(ctx, apps))
}

func checkDryRunOrgPolicy(ctx context.Context, apps []types.CrossPlatformApp, alreadyInstalled map[string]bool, settings config.CrossPlatformSettings) error {
	_, err := agentapi.CheckOrgPolicy(ctx, agentapi.SelectionResult{
		Apps:     pendingApps(apps, alreadyInstalled),
		Settings: settings,
	})
	return err
}
