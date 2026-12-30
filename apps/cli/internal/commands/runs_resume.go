package commands

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var resumeCommandLookPath func(string) (string, error)

func newRunsResumeCmd(repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) *cobra.Command {
	var source string
	var answers, answerFiles []string
	cmd := &cobra.Command{Annotations: map[string]string{catalogAnnotation: catalogRequired}, Use: "resume <run-id>", Short: "Resume an interrupted installation with unchanged configuration", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if viper.GetBool("dry-run") {
			return fmt.Errorf("resume does not support --dry-run; inspect saved work with devex runs show %s", args[0])
		}
		store, err := openTemplateStateStore()
		if err != nil {
			return err
		}
		run, err := store.GetRun(cmd.Context(), args[0])
		if err != nil {
			_ = store.Close()
			return formatStateNotFound("run", args[0], err)
		}
		if run.Fingerprint == "" {
			_ = store.Close()
			return fmt.Errorf("run %s has no saved fingerprint; start a new install", run.ID)
		}
		if run.Status == state.RunStatusSucceeded && run.Error == "" {
			_ = store.Close()
			return fmt.Errorf("run %s already succeeded", run.ID)
		}
		if len(run.ApplicationNames) > 0 {
			_ = store.Close()

			apps, settings, err := applicationsToResume(cmd.Context(), run, settings)
			if err != nil {
				return err
			}
			fingerprint, err := state.ApplicationFingerprint(apps, settings)
			if err != nil {
				return err
			}
			if fingerprint != run.Fingerprint {
				return fmt.Errorf("configuration/plan fingerprint differs from run %s; restore the original configuration or start a new install", run.ID)
			}
			return runPlainInstall(state.WithResumeParent(cmd.Context(), run.ID), cmd.OutOrStdout(), apps, repo, settings, provider)
		}
		defer store.Close()
		if run.Action != templates.LifecycleInstall {
			return fmt.Errorf("resume currently supports installation runs only")
		}
		if source == "" {
			source = run.Source
		}
		if source == "" {
			return fmt.Errorf("supply --template with the original template path or id")
		}
		home, err := utils.GetHomeDir()
		if err != nil {
			return err
		}
		manager := templates.NewTemplateManager(home)
		planner := newTemplatePlanner(manager, settings, repo, provider)
		planner.LookPath = templates.ReplayLookPath(run.CommandProbes, resumeCommandLookPath)
		livePresent := planner.AppPresent
		planner.AppPresent = templates.ReplayAppPresent(run.AppProbes, nil)
		// Both plans below share answers read once, so an answer file such as
		// /dev/stdin is not read twice.
		inputOptions, err := templates.InputResolverOptions{Answers: answers, AnswerFiles: answerFiles, NonInteractive: true}.WithAnswerFilesLoaded()
		if err != nil {
			return err
		}
		planOptions := templates.PlanOptions{Action: run.Action, InputOptions: inputOptions}
		plan, err := planner.Plan(cmd.Context(), source, planOptions)
		if err != nil {
			return err
		}
		fingerprint, err := templateexec.PlanFingerprint(*plan)
		if err != nil {
			return err
		}
		if fingerprint != run.Fingerprint {
			return fmt.Errorf("configuration/plan fingerprint differs from run %s; restore the original configuration and answers or start a new install", run.ID)
		}
		toolState := func(step templates.PlannedStep) (gone, known bool) {
			return catalogStepGone(cmd.Context(), settings, step)
		}
		repeat, err := checkReplayedProbes(cmd.Context(), store, run, planner, livePresent, toolState, source, *plan, planOptions)
		if err != nil {
			return err
		}
		resumeProvider := provider
		if provider == nil || provider() == nil {
			pb, err := bootstrap.NewPluginBootstrap(viper.GetBool("skip-plugin-download") || viper.GetBool("offline"))
			if err != nil {
				return err
			}
			if err := pb.Initialize(cmd.Context()); err != nil {
				return err
			}
			resumeProvider = func() *bootstrap.PluginBootstrap { return pb }
			// The policy check downloads a missing plugin through pb, so it must
			// read that plugin's schema through pb too.
			security.SetSchemaLoader(pb.Schemas())
		}
		executor, err := templatePluginExecutorResolver(resumeProvider)
		if err != nil {
			return err
		}
		runtime, err := newTemplateRuntime(store, executor, settings)
		if err != nil {
			return err
		}
		result, err := runtime.Execute(cmd.Context(), *plan, templateexec.ExecuteOptions{Concurrency: installConcurrency(), ResumeRunID: run.ID, RepeatSteps: repeat, Source: source, PluginSettings: settings.Plugins})
		reportContinuedFailures(cmd.ErrOrStderr(), result)
		if result != nil {
			fmt.Fprintf(cmd.OutOrStdout(), "Resume attempt: %s\n", result.RunID)
		}
		return err
	}}
	cmd.Flags().StringVar(&source, "template", "", "Original template ID or path (defaults to saved source)")
	cmd.Flags().StringArrayVar(&answers, "answer", nil, "Original template answers (key=value)")
	cmd.Flags().StringArrayVar(&answerFiles, "answer-file", nil, "Files containing original template answers")
	return cmd
}

// applicationsToResume rebuilds the applications of an install run the way
// devex install selected them: with the user's `applications:` entries and each
// application's recorded channel, which can come from --channel.
func applicationsToResume(ctx context.Context, run *state.TemplateRun, settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, config.CrossPlatformSettings, error) {
	_, settings, _, err := agentapi.ConfiguredApplications(ctx, settings)
	if err != nil {
		return nil, settings, err
	}
	catalog := settings.GetAllApps()
	// Resolve dependencies against the whole catalog, as selection did.
	aliases := types.DependencyAliases(catalog)
	apps := make([]types.CrossPlatformApp, 0, len(run.ApplicationNames))
	for _, name := range run.ApplicationNames {
		index := slices.IndexFunc(catalog, func(app types.CrossPlatformApp) bool { return app.Name == name })
		if index < 0 {
			return nil, settings, fmt.Errorf("application %s no longer exists in current configuration", name)
		}
		app := catalog[index]
		app.SelectedOptionID = run.ApplicationChannels[name]
		app.DependencyApps = types.DependencyTargets(app, aliases)
		apps = append(apps, app)
	}
	// The fingerprint covers `channels:` and `stack:`. DEVEX_CHANNEL can't be
	// told from the run's own --channel, but one that no application uses is new.
	if channel := strings.TrimSpace(viper.GetString("channel")); channel != "" && !slices.ContainsFunc(apps, func(app types.CrossPlatformApp) bool {
		chosen, err := app.WithChannel(channel)
		return err == nil && chosen.SelectedChannel() == app.SelectedChannel()
	}) {
		return nil, settings, fmt.Errorf("run %s didn't use install channel %q; unset DEVEX_CHANNEL or start a new install", run.ID, channel)
	}
	return apps, settings, nil
}

// catalogStepGone reports whether the application that a step installs from the
// catalog is no longer on this host. known is false when nothing on the host can
// tell, such as for a library that has no command and whose plugin can't answer.
func catalogStepGone(ctx context.Context, settings config.CrossPlatformSettings, step templates.PlannedStep) (gone, known bool) {
	if step.App == nil || (!step.CatalogArgs && step.App.InstallMethod != types.InstallMethodPlugin) {
		return false, false
	}
	catalog := settings.GetAllApps()
	index := slices.IndexFunc(catalog, func(app types.CrossPlatformApp) bool { return app.Name == step.App.Name })
	if index < 0 {
		return false, false
	}
	app := catalog[index]
	opt := app.SelectedOption()
	if opt.Provider != step.App.InstallMethod {
		return false, false
	}
	if tui.BinaryPresent(opt) {
		return false, true
	}
	lookPath := templates.ReplayLookPath(nil, resumeCommandLookPath)
	for _, binary := range catalogAppBinaries(settings, app.Name, "") {
		if _, err := lookPath(binary); err == nil {
			return false, true
		}
	}
	if installed, known := installers.InstalledOnHost(ctx, app); known {
		return !installed, true
	}
	declared := opt.InstalledBinary() != ""
	return declared, declared
}

// stepsNeededBy returns the IDs of the steps that id waits for, directly or
// through other steps.
func stepsNeededBy(id string, steps []templates.PlannedStep) []string {
	dependsOn := make(map[string][]string, len(steps))
	for _, step := range steps {
		dependsOn[step.ID] = step.DependsOn
	}
	var needed []string
	for queue := slices.Clone(dependsOn[id]); len(queue) > 0; queue = queue[1:] {
		if !slices.Contains(needed, queue[0]) {
			needed = append(needed, queue[0])
			queue = append(queue, dependsOn[queue[0]]...)
		}
	}
	return needed
}

// checkReplayedProbes refuses a resume when the host changed under a step that
// has not run yet. The plan is replayed with the run's recorded command_exists
// and installed-app results so a run that installed a command itself can still
// resume; but a pending step that the live host would no longer plan (for
// example a Docker install step after the user installed another Docker engine)
// must not run, and neither must one that needs a tool removed since the run
// started. livePresent checks the live host for installed apps.
//
// It returns the completed steps to run again: those that installed a tool which
// is now gone and which a step that has yet to run needs. toolState reports
// whether a step's tool is gone, if the host can tell.
func checkReplayedProbes(ctx context.Context, store state.StateStore, run *state.TemplateRun, planner templates.TemplatePlanner, livePresent func(name, declared string, commandFound bool) bool, toolState func(templates.PlannedStep) (gone, known bool), source string, replayed templates.ExecutionPlan, opts templates.PlanOptions) ([]string, error) {
	planner.LookPath = resumeCommandLookPath
	planner.AppPresent = livePresent
	spec, live, err := planner.PlanWithSpec(ctx, source, opts)
	if err != nil {
		return nil, err
	}
	livePlanned := make(map[string]bool, len(live.Steps))
	for _, step := range live.Steps {
		livePlanned[step.ID] = true
	}
	completed, err := templateexec.CompletedSteps(ctx, store, run.ID, replayed)
	if err != nil {
		return nil, err
	}
	// Only a completed idempotent step is inherited; resume runs every other
	// step again.
	var rerun []templates.PlannedStep
	for _, step := range replayed.Steps {
		if !completed[step.ID] || !step.Idempotent {
			rerun = append(rerun, step)
		}
	}
	for _, step := range rerun {
		if livePlanned[step.ID] {
			continue
		}
		return nil, fmt.Errorf("the host changed since run %s started: step %s would run again but the live host would no longer plan it (a command its condition checks, or the app it installs, is now present or gone); start a new install instead of resuming", run.ID, step.ID)
	}

	// Plan with the commands and apps that were missing then still missing, so
	// that a step this adds to the replayed plan is there because something is
	// gone. What the run itself installed must not count as a change.
	missing := func(probes map[string]bool) map[string]bool {
		absent := maps.Clone(probes)
		maps.DeleteFunc(absent, func(_ string, present bool) bool { return present })
		return absent
	}
	planner.LookPath = templates.ReplayLookPath(missing(run.CommandProbes), resumeCommandLookPath)
	planner.AppPresent = templates.ReplayAppPresent(missing(run.AppProbes), livePresent)
	reduced, err := planner.Plan(ctx, source, opts)
	if err != nil {
		return nil, err
	}
	replayedSteps := make(map[string]bool, len(replayed.Steps))
	for _, step := range replayed.Steps {
		replayedSteps[step.ID] = true
	}
	for _, step := range rerun {
		for _, needed := range stepsNeededBy(step.ID, reduced.Steps) {
			// livePlanned leaves out a tool that is installed under another
			// command name now.
			if !replayedSteps[needed] && livePlanned[needed] {
				return nil, fmt.Errorf("the host changed since run %s started: step %s would run again but needs step %s, which the run left out because its tool was installed then and is now gone; start a new install instead of resuming", run.ID, step.ID, needed)
			}
		}
	}

	var repeat []string
	for _, step := range replayed.Steps {
		if !completed[step.ID] || !step.Idempotent || !livePlanned[step.ID] ||
			!slices.ContainsFunc(rerun, func(later templates.PlannedStep) bool {
				return slices.Contains(stepsNeededBy(later.ID, replayed.Steps), step.ID)
			}) {
			continue
		}
		gone, known := toolState(step)
		// Only a condition the template wrote says which command a step installs.
		// The planner's own steps can add a library, which has no command.
		if !known && slices.ContainsFunc(spec.Lifecycle[run.Action], func(s templates.TemplateStepSpec) bool { return s.ID == step.ID }) {
			if gone, err = plannedForMissingCommand(ctx, planner, live, source, opts, step.ID); err != nil {
				return nil, err
			}
		}
		if gone {
			repeat = append(repeat, step.ID)
		}
	}
	return repeat, nil
}

// plannedForMissingCommand reports whether the live plan has the step only
// because a command is missing: with every missing command there, its condition
// leaves it out.
func plannedForMissingCommand(ctx context.Context, planner templates.TemplatePlanner, live *templates.ExecutionPlan, source string, opts templates.PlanOptions, id string) (bool, error) {
	missing := map[string]bool{}
	for name, present := range live.CommandProbes {
		if !present {
			missing[name] = true
		}
	}
	if len(missing) == 0 {
		return false, nil
	}
	planner.LookPath = templates.ReplayLookPath(missing, resumeCommandLookPath)
	planner.AppPresent = templates.ReplayAppPresent(live.AppProbes, nil)
	satisfied, err := planner.Plan(ctx, source, opts)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(satisfied.Steps, func(step templates.PlannedStep) bool { return step.ID == id }), nil
}
