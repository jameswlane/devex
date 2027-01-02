package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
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
	// The writer removes the colors when the output is not a terminal.
	_, _ = lipgloss.Fprintln(os.Stdout, model.renderInstallPlan())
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
		fmt.Println("Setup has applications left to install.")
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
	case selectedShell == shellrc.PowerShell:
		fmt.Println(powerShellHint)
	case model.shellSwitched:
		fmt.Printf("\nYour shell has been switched to %s. Please restart your terminal\n", selectedShell)
		fmt.Printf("or run 'exec %s' to start using your new environment.\n", selectedShell)
	default:
		fmt.Printf("\nYour environment is configured for %s.\n", selectedShell)
	}

	if hints := model.renderSetupHints(); hints != "" {
		fmt.Printf("\n%s", hints)
	}
	if left := model.renderGnomeExtensionsLeft(); left != "" {
		fmt.Printf("\n%s", left)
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
	ctx, release := keepawake.NewRun(ctx)
	defer release()
	log.Info("Running automated setup with default selections")

	// Create a minimal setup model with default selections for automation
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return err
	}
	model.git.automated = true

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
	if err := model.selections.conflicts.err; err != nil {
		return err
	}
	for _, note := range model.selections.conflicts.warnings {
		fmt.Println(note)
	}
	if err := joinPlanChannelErrors(plan); err != nil {
		return err
	}
	if need := model.selections.homebrew.need; len(need.Apps) > 0 {
		if !viper.GetBool("dry-run") || !need.Planned {
			return fmt.Errorf("%w. To leave out a default tool, use --skip-default", need.Refusal())
		}
		fmt.Println(need.Warning())
	}

	if err := model.preflightGitPlugins(ctx); err != nil {
		return err
	}
	model.loadAutomatedGitIdentity(ctx)

	apps := planApps(plan)
	defer func() {
		for _, line := range agentapi.DroppedAppWarnings(repo, agentapi.SelectionResult{Apps: apps, Settings: settings}) {
			fmt.Println(line)
		}
	}()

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
	if splitsByTerminal || macDockerPlan(plan) {
		// The plugins say which terminal each app needs, so they load before the plan.
		if splitsByTerminal && !viper.GetBool("dry-run") {
			initializePlugins()
		}
		var manager *sdk.ExecutableManager
		if model.pluginBootstrap != nil {
			manager = model.pluginBootstrap.GetManager()
		}
		// A second plugin query must not turn a confirmed installation into a
		// refusal or a prerequisite that still needs the other terminal.
		pending := pendingApps(apps, model.selections.alreadyInstalled)
		planCtx := tui.WithOutcomeRecorder(ctx, model.installation.outcomeRecorder())
		terminal = planTerminalInstalls(planCtx, pending, repo, manager, viper.GetBool("dry-run"))
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, name := range terminal.Present {
			model.selections.alreadyInstalled[name] = true
		}
		present := tui.InstalledSubset(apps, model.selections.alreadyInstalled)
		terminal.Ready = append(terminal.Ready, present...)
		terminal.TrackDocker(ctx, present)
		model.selections.checkWarnings = make(map[string]string)
		model.installation.failedRequirements = desktopWarnings(ctx, apps, model.selections.alreadyInstalled, model.selections.checkWarnings)
		if len(model.installation.failedRequirements) > 0 {
			terminal.RefuseDesktop()
		}
		for _, name := range terminal.Administrator {
			model.installation.outcomeRecorder().Record(name, tui.OutcomeAdministratorRequired, installers.ErrAdministratorRights)
		}
		model.installation.deferredApps = terminal.DeferredApps()
		model.installation.deferredReasons = deferredReasons(terminal)
		model.installation.waitingForDocker = len(terminal.Waiting) > 0
		model.installation.refused = terminal.Refused
		if !viper.GetBool("dry-run") && len(terminal.Refused) > 0 {
			if err := model.recordRefusals(ctx, apps); err != nil {
				return err
			}
			for _, failure := range terminal.Refused {
				model.installation.outcomeRecorder().Record(failure.Name, failure.Outcome, failure.Err)
				model.installation.addError(fmt.Sprintf("%s: %v", failure.Name, failure.Err))
			}
		}
	}
	// Policy refuses new installs only, so it runs once every installed app is
	// known, and before any follow-up command is printed.
	if viper.GetBool("dry-run") {
		if err := checkDryRunOrgPolicy(ctx, apps, model.selections.alreadyInstalled, settings); err != nil {
			return err
		}
	}
	defer func() { result = terminal.Report(os.Stdout, result) }()
	// The apps that this terminal or another one installs, in the order they are
	// planned, as one for another terminal can need one of this terminal.
	asked := slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool {
		return !slices.Contains(terminal.Other, app.Name) && !slices.ContainsFunc(terminal.Ready, func(ready types.CrossPlatformApp) bool { return ready.Name == app.Name })
	})
	apps = terminal.Ready
	slow := map[string]pluginPreview{}
	var refused []string
	if viper.GetBool("dry-run") {
		refusals := previewRefusals(ctx, pendingApps(asked, model.selections.alreadyInstalled), settings.Plugins, slow)
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, refusal := range refusals {
			refused = append(refused, refusal.Name)
		}
		terminal.Other = slices.DeleteFunc(terminal.Other, func(name string) bool { return slices.Contains(refused, name) })
		// The plan marks them, and the lines below it say why.
		model.installation.refused = slices.Concat(terminal.Refused, refusals)
		if slices.ContainsFunc(asked, func(app types.CrossPlatformApp) bool {
			return app.SelectedOption().SystemRequirements.DockerDesktop && slices.Contains(refused, app.Name)
		}) {
			terminal.RefuseDesktop()
		}
		defer func() {
			for _, refusal := range refusals {
				fmt.Printf("%s would fail: %v\n", refusal.Name, refusal.Err)
			}
		}()
	}
	model.refreshWithPreviews(ctx, plan, slow)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Display the planned installation to the user
	printAutomatedSetupPlan(model)
	if viper.GetBool("dry-run") {
		names := make([]string, 0, len(plan))
		for _, app := range planApps(plan) {
			names = append(names, app.Name)
		}
		lines, err := config.OriginLines(settings, names)
		for _, line := range lines {
			fmt.Println(line)
		}
		return errors.Join(err, installpreview.Result(refused), model.ohMyZshRefusal())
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
	model.beginSystemUndo(ctx)
	failures, err := installAutomatedApps(ctx, apps, model.selections.alreadyInstalled, model.installation.outcomeRecorder(), settings, repo)
	if err != nil {
		// The apps that did run may have changed startup files.
		model.finishSystemUndo()
		fmt.Printf("\n%s", model.renderChangeInventory())
		return err
	}

	for _, failure := range failures {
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
	// Completion has printed the refusals. Keep the follow-up commands.
	terminal.Refused = nil
	model.logCompletion()

	return model.CompletionError()
}

// Automated setup does not use the streaming installer's run. Record the
// apps rejected before its batch so their failed operations can be inspected.
func (m *SetupModel) recordRefusals(ctx context.Context, apps []types.CrossPlatformApp) error {
	var refused []types.CrossPlatformApp
	for _, app := range apps {
		if m.installation.refusal(app.Name) != nil {
			refused = append(refused, app)
		}
	}
	run, err := state.StartApplicationRun(ctx, refused, m.settings)
	if err != nil {
		return err
	}
	var cause, recordErr error
	for _, failure := range m.installation.refused {
		cause = errors.Join(cause, fmt.Errorf("%s: %w", failure.Name, failure.Err))
		recordErr = errors.Join(recordErr, run.CompleteApp(ctx, failure.Name, failure.Err))
	}
	return errors.Join(recordErr, run.Finish(ctx, cause))
}

func (is *InstallationState) refusal(name string) error {
	for _, failure := range is.refused {
		if failure.Name == name {
			return failure.Err
		}
	}
	return nil
}

// previewRefusals asks the installed plugins about apps, and returns the ones
// that they refuse or that need a refused one. A dry run of setup fetches no
// plugin, so it can't tell for an app whose plugin is not installed yet.
func previewRefusals(ctx context.Context, apps []types.CrossPlatformApp, settings map[string]map[string]any, slow map[string]pluginPreview) []tui.AppResult {
	if ctx.Err() != nil {
		return nil
	}
	plugins, err := bootstrap.NewPreviewPlugins(false)
	if err != nil {
		log.Debug("Plugins can't describe this dry run", "error", err)
		return nil
	}
	installpreview.Prepare(ctx, plugins, apps)
	dependencies := types.InRunDependencies(apps)
	var names []string
	var refusals []tui.AppResult
	for _, app := range apps {
		if ctx.Err() != nil {
			break
		}
		var desc sdk.Description
		var refused *installpreview.RefusedError
		if dependency := installpreview.FailedDependency(app.Name, dependencies, names); dependency != "" {
			err = fmt.Errorf("dependency %s cannot be installed", dependency)
		} else if desc, _, err = installpreview.Describe(ctx, plugins, app, settings, false); !errors.As(err, &refused) {
			if errors.Is(err, installpreview.ErrTimeout) {
				reason := installpreview.TimeoutNote(installpreview.Timeout)
				slow[app.Name] = pluginPreview{reason: reason}
				fmt.Printf("%s: %s\n", app.Name, reason)
			} else if desc.Partial {
				slow[app.Name] = pluginPreview{description: &desc}
			}
			continue
		}
		names = append(names, app.Name)
		refusals = append(refusals, tui.AppResult{Name: app.Name, Outcome: tui.OutcomeFailed, Err: err})
	}
	return refusals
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
	source := inventory.ApplicationList(settings)
	var registered []types.CrossPlatformApp
	defer func() {
		if err := tui.RemoveOldStartupLines(ctx, repo, settings, registered, func(line string) { fmt.Println(line) }); err != nil {
			log.Warn("Could not remove old startup lines", "error", err)
			fmt.Printf("Warning: could not remove old startup lines: %v\n", err)
		}
	}()
	// Apps run in plan order (prerequisites first); an app whose in-run
	// prerequisite failed is not installed.
	inRunDeps := tui.InRunDependencies(apps)
	failed := make(map[string]bool)
	fail := func(name string, err error, format string) {
		failed[name] = true
		outcome := tui.ChangeFailure(err)
		outcomes.Record(name, outcome, err)
		message := fmt.Sprintf(format, name, err)
		if outcome != tui.OutcomeFailed {
			message = outcome.FailureMessage(name, err)
		}
		failures = append(failures, message)
	}
	var skipped []types.CrossPlatformApp
	for _, app := range apps {
		if alreadyInstalled[app.Name] || batch.Preinstalled[app.Name] {
			skipped = append(skipped, app)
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
		settleLifecycle := tui.StartLifecycle(repo, app)
		err := installAutomatedApp(appCtx, app, settings, repo)
		settleLifecycle(err)
		if err != nil {
			if authErr := tui.AuthorizeInstallation(ctx, []types.CrossPlatformApp{app}, false); authErr != nil {
				outcomes.Record(app.Name, tui.OutcomeFailed, err)
				return nil, authErr
			}
			fail(app.Name, err, "failed to install %s: %v")
			continue
		}
		if err := source.Register(appCtx, repo, app, func(recErr error) {
			log.Warn("Could not record the installed version", "app", app.Name, "error", recErr)
		}); err != nil {
			fail(app.Name, err, "failed to register %s: %v")
			continue
		}
		if err := tui.RecordLifecycle(repo, app.Name, true); err != nil {
			log.Warn("Could not record install state", "app", app.Name, "error", err)
		}
		registered = append(registered, app)
		outcome := tui.InstalledOutcome(app)
		outcomes.Record(app.Name, outcome, nil)
		if outcome == tui.OutcomeRestartNeeded {
			fmt.Println(tui.RestartMessage(app.Name))
		}
	}
	for _, u := range tui.UpdateInstalled(ctx, repo, settings, skipped, nil) {
		for _, line := range u.Lines {
			fmt.Println(line)
		}
		if u.Outcome() == tui.OutcomeCanceled {
			outcomes.Record(u.Name, tui.OutcomeCanceled, u.Err)
			continue
		}
		if u.Err != nil {
			fail(u.Name, u.Err, "failed to update %s: %v")
			continue
		}
		if u.Updated || u.Restart {
			fmt.Println(u.Status())
		}
		outcomes.Record(u.Name, u.Outcome(), nil)
	}
	return failures, ctx.Err()
}

// RunAutomatedApplicationList is automated setup for an explicit applications
// list. apps is the resolved list; install installs it or, in a dry run,
// previews it together with the Git host prerequisites it is given, so one
// policy check covers both.
//
// The steps around install follow RunAutomatedSetup. Only DevEx's general shell
// defaults (tool-shell setup) are left out: a list gets the startup lines its
// own apps declare, and nothing else.
func RunAutomatedApplicationList(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, install func(ctx context.Context, hostApps []types.CrossPlatformApp) error) error {
	ctx, release := keepawake.NewRun(ctx)
	defer release()
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return err
	}
	model.git.automated = true
	ctx = shellrc.WithShell(ctx, model.getSelectedShell())
	if viper.GetBool("dry-run") {
		return model.previewApplicationList(ctx, install)
	}

	if err := model.preflightGitPlugins(ctx); err != nil {
		return err
	}
	if model.ohMyZshStep() != nil {
		if err := initializeAutomatedPlugins(ctx, model); err != nil {
			log.Warn("Plugin initialization failed", "error", err)
		}
		if err := model.preflightOhMyZsh(ctx); err != nil {
			return fmt.Errorf("oh-my-zsh setup: %w", err)
		}
		fmt.Print(model.renderOhMyZshPreview())
	}

	model.beginSystemUndo(ctx)
	installErr := install(ctx, nil)
	if ctx.Err() != nil || errors.Is(installErr, tui.ErrSudoAuthorization) {
		// The apps that did run may have changed startup files.
		model.finishSystemUndo()
		model.printHostResults(os.Stdout)
		if installErr != nil {
			return installErr
		}
		return ctx.Err()
	}

	// Failed apps, and apps left for another terminal, don't stop the other steps.
	if err := model.applyOhMyZsh(ctx, model.pluginBootstrap); err != nil {
		model.installation.addError(fmt.Sprintf("Shell configuration failed: %v", err))
	}
	if err := model.configureApplicationListGit(ctx); err != nil {
		model.installation.addError(fmt.Sprintf("Git configuration: %v", err))
	}
	model.finishSystemUndo()
	model.printHostResults(os.Stdout)
	printSetupHints(apps, model.git.hostHints)
	fmt.Print(model.renderGnomeExtensionsLeft())
	model.logCompletion()

	setupErr := model.CompletionError()
	switch {
	case setupErr == nil:
		return installErr
	case installErr == nil || errors.Is(installErr, tui.ErrPendingInstalls):
		// The exit code for apps left to install must not hide a failure.
		return setupErr
	default:
		return errors.Join(installErr, setupErr)
	}
}

// previewApplicationList prints what RunAutomatedApplicationList would do.
func (m *SetupModel) previewApplicationList(ctx context.Context, install func(context.Context, []types.CrossPlatformApp) error) error {
	hostApps, err := PendingGitHostApps(ctx, m.repo, m.settings)
	if err != nil {
		return err
	}
	installErr := install(ctx, hostApps)
	// As in a real run, failing apps don't stop the other steps.
	var failing *installpreview.AppsError
	if installErr != nil && !errors.Is(installErr, tui.ErrPendingInstalls) && !errors.As(installErr, &failing) {
		return installErr
	}
	if m.ohMyZshStep() != nil {
		// Offline, this only discovers installed plugins.
		if m.pluginBootstrap, err = bootstrap.NewPluginBootstrap(true); err != nil {
			return err
		}
		m.refreshPluginPreviews(ctx, nil)
		fmt.Print(m.renderOhMyZshPreview())
	}
	m.loadRequestedGitIdentity(ctx)
	if m.gitIdentityChanges() {
		fmt.Print(m.renderGitIdentityPreview())
	}
	fmt.Print(m.renderGitDefaultsPreview())
	if m.vcsHostName() != "" {
		apps, err := m.gitHostPrerequisiteApps()
		if err != nil {
			return err
		}
		if err := checkDryRunOrgPolicy(ctx, apps, skippableInstalledApps(ctx, m.repo, apps), m.settings); err != nil {
			return err
		}
		m.printGitHostPlan(apps)
	}
	fmt.Print(m.renderGnomeExtensionsPreview())
	if refusal := m.ohMyZshRefusal(); refusal != nil {
		if errors.Is(installErr, tui.ErrPendingInstalls) {
			return refusal // as JoinRecordError, a failure decides the exit status
		}
		return errors.Join(installErr, refusal)
	}
	return installErr
}

func (m *SetupModel) printGitHostPlan(apps []types.CrossPlatformApp) {
	for _, app := range apps {
		fmt.Println("Required by vcs-host:", app.Name)
	}
	fmt.Print(m.hostPreview())
}

// loadRequestedGitIdentity reads the global Git identity only when the
// configuration has Git settings to compare it with.
func (m *SetupModel) loadRequestedGitIdentity(ctx context.Context) {
	if len(m.settings.Dotfiles.Git) > 0 || strings.TrimSpace(viper.GetString("setup.git.name")) != "" || strings.TrimSpace(viper.GetString("setup.git.email")) != "" {
		m.loadAutomatedGitIdentity(ctx)
	}
}

// gitIdentityChanges reports whether setup would write a Git name or email that
// differs from the existing one.
func (m *SetupModel) gitIdentityChanges() bool {
	name, email := strings.TrimSpace(m.git.gitFullName), strings.TrimSpace(m.git.gitEmail)
	return (name != "" && name != m.git.existingName) || (email != "" && email != m.git.existingEmail)
}

// configureApplicationListGit applies the configured Git identity, aliases and
// settings, then the Git host with its prerequisites.
func (m *SetupModel) configureApplicationListGit(ctx context.Context) error {
	var hostApps []types.CrossPlatformApp
	host := m.vcsHostName() != ""
	if host {
		var err error
		if hostApps, err = m.gitHostPrerequisiteApps(); err != nil {
			return err
		}
		m.printGitHostPlan(hostApps)
	}
	m.loadRequestedGitIdentity(ctx)
	if !host && len(m.settings.Dotfiles.Git) == 0 && !m.gitIdentityChanges() {
		if label := m.gitIdentityLabel(); label != "" {
			m.installation.addChange("Git identity kept: " + label)
		}
		return nil
	}
	plugins, err := m.initializePlugins(ctx)
	if err != nil {
		return err
	}
	if len(hostApps) > 0 {
		installed := tui.SkippableInstalledApps(m.repo, hostApps, installedAppsCheck(ctx, hostApps))
		failures, err := installAutomatedApps(ctx, hostApps, installed, m.installation.outcomeRecorder(), m.settings, m.repo)
		if err != nil {
			return err
		}
		if len(failures) > 0 {
			return fmt.Errorf("vcs-host prerequisites: %s", strings.Join(failures, ", "))
		}
	}
	return m.handleGitConfiguration(ctx, plugins)
}

// printSetupHints prints the next steps the apps' catalog entries give in
// setup_hint, except those already printed.
func printSetupHints(apps []types.CrossPlatformApp, printed []string) {
	seen := map[string]bool{"": true}
	for _, hint := range printed {
		seen[hint] = true
	}
	for _, app := range apps {
		hint := strings.TrimSpace(app.SetupHint)
		if !seen[hint] {
			seen[hint] = true
			fmt.Println("Next step:", hint)
		}
	}
}

// gitHostPrerequisiteApps returns the Git host's prerequisites when setup
// installs an explicit application list. The model's default selections aren't
// installed then, so --channel must not reach the prerequisites through them.
func (m *SetupModel) gitHostPrerequisiteApps() ([]types.CrossPlatformApp, error) {
	host := &SetupModel{freshSystem: m.freshSystem, repo: m.repo, settings: m.settings, system: m.system}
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
	apps, err := GitHostApps(repo, settings)
	if err != nil || len(apps) == 0 {
		return nil, err
	}
	return pendingApps(apps, skippableInstalledApps(ctx, repo, apps)), nil
}

// GitHostApps includes prerequisites that are already present on the host.
func GitHostApps(repo types.Repository, settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, error) {
	if configuredStack().Roles["vcs-host"] == "" {
		return nil, nil
	}
	model, err := createAutomatedSetupModel(repo, settings)
	if err != nil {
		return nil, err
	}
	return model.gitHostPrerequisiteApps()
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
