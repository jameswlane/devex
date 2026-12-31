package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Batch execution retains the normal application installer, including its hooks
// and audit behavior, while sharing the persisted lifecycle compensation journal.
type batchStepExecutor struct {
	apps     map[string]types.CrossPlatformApp
	repo     types.Repository
	settings config.CrossPlatformSettings
}

func (e batchStepExecutor) ExecuteStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error) {
	app := e.apps[step.ID]
	err := installApplication(ctx, app, e.settings, e.repo)
	return nil, err
}
func (e batchStepExecutor) PrepareCompensation(ctx context.Context, step templates.PlannedStep) (templateexec.Compensation, error) {
	return (templateexec.PluginStepExecutor{PluginSettings: e.settings.Plugins}).PrepareCompensation(ctx, step)
}

var getBatchRollbackInstaller = installers.GetInstaller

func (e batchStepExecutor) Compensate(ctx context.Context, c templateexec.Compensation) error {
	if c.Kind == "noop" {
		return nil
	}
	if c.Kind != "package-remove" {
		return fmt.Errorf("unsupported batch compensation %q", c.Kind)
	}
	method, ok := strings.CutPrefix(c.Request.Plugin, providers.PluginPrefix)
	policy := providers.Policy(method)
	if !ok || !policy.Known || !policy.Reversible {
		return fmt.Errorf("cannot reverse %s", c.Request.Plugin)
	}
	installer := getBatchRollbackInstaller(installers.WithItemScope(ctx, c.Scope), method)
	if installer == nil {
		return fmt.Errorf("%s installer unavailable", method)
	}
	if err := installer.Uninstall(strings.Join(c.Request.Args, " "), e.repo); err != nil {
		return err
	}
	if c.AppName != "" {
		return e.repo.DeleteApp(c.AppName)
	}
	return nil
}

func runRollbackBatch(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) error {
	if err := channels.CheckRefusedChannelSwitches(repo, apps); err != nil {
		return err
	}
	if err := prepareApplicationInstallers(ctx, provider); err != nil {
		return err
	}
	skipped := previewSkippedApps(ctx, repo, apps, nil, true, true)
	for _, app := range tui.InstalledSubset(apps, skipped) {
		fmt.Fprintf(out, "skipped %s (already installed)\n", app.Name)
	}
	apps = slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return skipped[app.Name] })
	if err := tui.CheckRollbackTerminals(ctx, apps, repo, nil, false); err != nil {
		return err
	}
	apps, err := settleExistingDocker(ctx, out, apps, repo, settings.HomeDir)
	if err != nil || len(apps) == 0 {
		return err
	}
	store, err := openTemplateStateStore()
	if err != nil {
		return err
	}
	defer store.Close()
	plan := templates.ExecutionPlan{ID: fmt.Sprintf("app-batch-%d", time.Now().UnixNano()), TemplateID: "app-batch", Action: templates.LifecycleInstall}
	executor := batchStepExecutor{apps: make(map[string]types.CrossPlatformApp), repo: repo, settings: settings}
	for i, app := range apps {
		legacy := app.ToLegacyAppConfig()
		cfg := &legacy
		id := fmt.Sprintf("app-%d", i)
		executor.apps[id] = app
		opt := app.SelectedOption()
		var args []string
		if req, err := opt.ResolvePackages(); err == nil && (len(req.Options) > 0 || len(req.Packages) > 0) {
			args = append(append([]string(nil), req.Options...), req.Packages...)
		} else {
			args = strings.Fields(cfg.InstallCommand)
		}
		plan.Steps = append(plan.Steps, templates.PlannedStep{ID: id, Type: templates.StepTypeApp, App: cfg, DisplayName: app.Name, Request: templates.ExecutionRequest{Plugin: "package-manager-" + cfg.InstallMethod, Command: "install", Args: args}})
	}
	runtime := templateexec.NewExecutionRuntime(store, nil)
	runtime.Executors[templates.StepTypeApp] = executor
	result, err := runtime.Execute(ctx, plan, templateexec.ExecuteOptions{RollbackOnFailure: true})
	reportRollback(out, result)
	if err != nil {
		return err
	}
	failRegistration := func(cause error) error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		outcomes, recoveryErr := runtime.Rollback(cleanupCtx, plan.ID, false)
		result.Rollback = outcomes
		reportRollback(out, result)
		recordErr := store.CompleteRun(context.WithoutCancel(ctx), plan.ID, state.RunStatusFailed, cause.Error())
		return errors.Join(cause, recoveryErr, recordErr)
	}
	for _, app := range apps {
		if err := inventory.RegisterInstalled(ctx, repo, app, func(recErr error) {
			log.Warn("Could not record the installed version", "app", app.Name, "error", recErr)
		}); err != nil {
			return failRegistration(err)
		}
	}
	if err := tui.RemoveOldStartupLines(ctx, repo, settings, apps, func(line string) { fmt.Fprintln(out, line) }); err != nil {
		log.Warn("Could not remove old startup lines", "error", err)
		fmt.Fprintf(out, "Warning: could not remove old startup lines: %v\n", err)
	}
	return nil
}

// existingDockerAction is what an install run does with an application on a
// Linux host that may already have Docker.
type existingDockerAction int

const (
	dockerInstalls    existingDockerAction = iota // not Docker, or no usable Docker to keep
	dockerReady                                   // skipped as already installed
	dockerNeedsRepair                             // dockerd stays; the Docker plugin makes it usable
)

func existingDocker(ctx context.Context, repo types.Repository, app types.CrossPlatformApp) existingDockerAction {
	if !installers.IsLinuxDockerOption(app.SelectedOption()) || tui.InstallUnfinished(repo, app) {
		return dockerInstalls
	}
	if ready, known := installers.DockerReady(ctx); known && ready {
		return dockerReady
	}
	if installers.DockerDaemonPresent() {
		return dockerNeedsRepair
	}
	return dockerInstalls
}

// previewExistingDocker reports what a run would do when this Linux host already
// has Docker, and whether that replaces the usual install preview.
func previewExistingDocker(ctx context.Context, out io.Writer, repo types.Repository, app types.CrossPlatformApp) bool {
	switch existingDocker(ctx, repo, app) {
	case dockerReady:
		fmt.Fprintf(out, "Would skip %s (already installed)\n", app.Name)
	case dockerNeedsRepair:
		if refusal := installers.DockerSetupRefusal(ctx); refusal != nil {
			fmt.Fprintf(out, "Would fail to set up the existing Docker daemon for %s: %v\n", app.Name, refusal)
			return true
		}
		fmt.Fprintf(out, "Would set up the existing Docker daemon for %s with %s; its packages stay as they are\n", app.Name, installers.DockerEnsureInstalledCommand)
	default:
		opt := app.SelectedOption()
		if opt.Provider != types.InstallMethodPlugin || !installers.IsLinuxDockerOption(opt) {
			return false
		}
		refusal := installers.DockerSetupRefusal(ctx)
		if refusal == nil {
			return false
		}
		fmt.Fprintf(out, "Would fail to install %s: %v\n", app.Name, refusal)
	}
	return true
}

// settleExistingDocker returns apps without a Docker that this Linux host
// already has, after repairing its daemon when needed. Docker the user already
// had is not DevEx's to reinstall, register or roll back.
func settleExistingDocker(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository, homeDir string) ([]types.CrossPlatformApp, error) {
	remaining := make([]types.CrossPlatformApp, 0, len(apps))
	for _, app := range apps {
		action := existingDocker(ctx, repo, app)
		if action == dockerInstalls {
			remaining = append(remaining, app)
			continue
		}
		if action == dockerNeedsRepair {
			if err := tui.RepairExistingDocker(ctx, app, homeDir, 0); err != nil {
				return nil, fmt.Errorf("set up the existing Docker daemon: %w", err)
			}
		}
		fmt.Fprintf(out, "skipped %s (already installed)\n", app.Name)
	}
	return remaining, nil
}

func reportRollback(out io.Writer, result *templateexec.ExecutionResult) {
	if result == nil {
		return
	}
	fmt.Fprintf(out, "Lifecycle run: %s\n", result.RunID)
	for _, outcome := range result.Rollback {
		fmt.Fprintf(out, "rollback %s: %s %s\n", outcome.StepID, outcome.Status, outcome.Detail)
	}
}

func reportContinuedFailures(out io.Writer, result *templateexec.ExecutionResult) {
	if result == nil {
		return
	}
	for _, failure := range result.ContinuedFailures {
		fmt.Fprintf(out, "Warning: step %q failed, continuing because of on_error: continue: %s\n", failure.StepID, failure.Error)
	}
}

// The compensation journal can remove a new package, but cannot undo a
// change to an existing app's configuration.
func rollbackSkips(repo types.Repository, apps []types.CrossPlatformApp, installed map[string]bool) map[string]bool {
	for _, app := range tui.InstalledSubset(apps, installed) {
		if !tui.CanUpdateInstalled(repo, app) {
			delete(installed, app.Name)
		}
	}
	return installed
}
