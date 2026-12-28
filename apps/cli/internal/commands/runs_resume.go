package commands

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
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

			apps := make([]types.CrossPlatformApp, 0, len(run.ApplicationNames))
			// Resolve dependencies against the whole catalog, as selection did.
			aliases := types.DependencyAliases(settings.GetAllApps())
			for _, name := range run.ApplicationNames {
				found := false
				for _, app := range settings.GetAllApps() {
					if app.Name == name {
						app.DependencyApps = types.DependencyTargets(app, aliases)
						apps = append(apps, app)
						found = true
						break
					}
				}
				if !found {
					return fmt.Errorf("application %s no longer exists in current configuration", name)
				}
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
		home, err := os.UserHomeDir()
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
		if err := checkReplayedProbes(cmd.Context(), store, run, planner, livePresent, source, *plan, planOptions); err != nil {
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
		result, err := runtime.Execute(cmd.Context(), *plan, templateexec.ExecuteOptions{Concurrency: installConcurrency(), ResumeRunID: run.ID, Source: source, PluginSettings: settings.Plugins})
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

// checkReplayedProbes refuses a resume when the host changed under a step that
// has not run yet. The plan is replayed with the run's recorded command_exists
// and installed-app results so a run that installed a command itself can still
// resume; but a pending step that the live host would no longer plan (for
// example a Docker install step after the user installed another Docker engine)
// must not run, and neither must one that needs a tool removed since the run
// started. livePresent checks the live host for installed apps.
func checkReplayedProbes(ctx context.Context, store state.StateStore, run *state.TemplateRun, planner templates.TemplatePlanner, livePresent func(name, declared string, commandFound bool) bool, source string, replayed templates.ExecutionPlan, opts templates.PlanOptions) error {
	if len(run.CommandProbes) == 0 && len(run.AppProbes) == 0 {
		return nil
	}
	planner.LookPath = resumeCommandLookPath
	planner.AppPresent = livePresent
	live, err := planner.Plan(ctx, source, opts)
	if err != nil {
		return err
	}
	livePlanned := make(map[string]bool, len(live.Steps))
	for _, step := range live.Steps {
		livePlanned[step.ID] = true
	}
	completed, err := templateexec.CompletedSteps(ctx, store, run.ID)
	if err != nil {
		return err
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
		return fmt.Errorf("the host changed since run %s started: step %s would run again but the live host would no longer plan it (a command its condition checks, or the app it installs, is now present or gone); start a new install instead of resuming", run.ID, step.ID)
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
		return err
	}
	replayedSteps := make(map[string]bool, len(replayed.Steps))
	for _, step := range replayed.Steps {
		replayedSteps[step.ID] = true
	}
	dependsOn := make(map[string][]string, len(reduced.Steps))
	for _, step := range reduced.Steps {
		dependsOn[step.ID] = step.DependsOn
	}
	for _, step := range rerun {
		seen := map[string]bool{}
		for queue := slices.Clone(dependsOn[step.ID]); len(queue) > 0; queue = queue[1:] {
			needed := queue[0]
			if seen[needed] {
				continue
			}
			seen[needed] = true
			// livePlanned leaves out a tool that is installed under another
			// command name now.
			if !replayedSteps[needed] && livePlanned[needed] {
				return fmt.Errorf("the host changed since run %s started: step %s would run again but needs step %s, which the run left out because its tool was installed then and is now gone; start a new install instead of resuming", run.ID, step.ID, needed)
			}
			queue = append(queue, dependsOn[needed]...)
		}
	}
	return nil
}
