package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentsandbox"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var installApplication = installers.InstallCrossPlatformApp
var prepareApplicationInstallers = initializeApplicationInstallers

// plainInstallSandboxProbe and plainInstallErrWriter are replaced in tests.
var (
	plainInstallSandboxProbe           = agentsandbox.DefaultProbe
	plainInstallErrWriter    io.Writer = os.Stderr
)

// preparePackageBatch shares the TUI's batched package transactions; tests replace it.
var preparePackageBatch = tui.PreparePackageBatch
var planTerminalInstalls = tui.PlanTerminalInstalls

// authorizeApplicationInstall checks sudo credentials before an app's own steps,
// as the TUI does, so a run without them fails early with ErrSudoAuthorization's
// guidance rather than partway through (#1046); tests replace it.
var authorizeApplicationInstall = tui.AuthorizeInstallation

// nativeInstaller resolves the installer for native state queries; tests replace it.
var nativeInstaller = installers.GetInstaller

// Query the native manager rather than trusting a potentially stale tracking row.
var nativeApplicationInstalled = func(ctx context.Context, app types.CrossPlatformApp) (bool, error) {
	opt := app.SelectedOption()
	if installers.IsLinuxDockerOption(opt) {
		satisfied, known := installers.DockerReady(ctx)
		return known && satisfied, nil
	}
	if opt.Provider == types.InstallMethodConfig {
		return true, nil // nothing but DevEx's record shows that it's applied
	}
	if !providers.Policy(opt.Provider).ProbeTracked {
		return false, nil
	}
	installer := nativeInstaller(installers.WithItemScope(ctx, opt.Scope), opt.Provider)
	if installer == nil {
		return false, fmt.Errorf("no installer for %s", opt.Provider)
	}
	if installers.UsesStructuredProviderItem(ctx, opt.Provider, opt.Config) {
		if plugin, ok := installer.(*installers.PluginBasedInstaller); ok {
			return plugin.IsInstalledItem(app.Name, opt.Config)
		}
	}
	// Query what status queries: structured packages and the selected kind.
	return installer.IsInstalled(app.ToLegacyAppConfig().PackageQueryCommand())
}

func initializeApplicationInstallers(ctx context.Context, provider pluginBootstrapProvider) error {
	if provider != nil {
		if pb := provider(); pb != nil {
			installers.InitializeWithPluginBootstrap(pb)
			return nil
		}
	}
	pb, err := bootstrap.NewPluginBootstrap(viper.GetBool("skip-plugin-download") || viper.GetBool("offline"))
	if err != nil {
		return fmt.Errorf("failed to initialize plugin bootstrap: %w", err)
	}
	if err := pb.Initialize(ctx); err != nil {
		return fmt.Errorf("failed to bootstrap plugins: %w", err)
	}
	installers.InitializeWithPluginBootstrap(pb)
	return nil
}

func runPlainInstall(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider) error {
	return runPlainInstallObserved(ctx, out, apps, repo, settings, provider, nil, true)
}

// installObserver receives each application's outcome: installed, restart_needed,
// skipped, not_run, cancelled, administrator_required or failed.
type installObserver func(app, status string, err error)

func runPlainInstallObserved(ctx context.Context, out io.Writer, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, provider pluginBootstrapProvider, observe installObserver, allowChannelSwitch bool) (result error) {
	ctx, release := keepawake.NewRun(ctx)
	defer release()
	if observe == nil {
		observe = func(string, string, error) {}
	}
	if !allowChannelSwitch {
		if err := channels.CheckRefusedChannelSwitches(repo, apps); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if unchanged := tui.UnchangedInstall(ctx, repo, settings, apps, nativeApplicationInstalled); len(apps) == 0 || len(unchanged) > 0 {
		if !matchesConfirmedUpdates(confirmedUpdates(ctx), unchanged) {
			failures := changedInstallPlan(unchanged)
			reportInstalledUpdates(out, failures, observe)
			return failures[0].Err
		}
		reportInstalledUpdates(out, unchanged, observe)
		fmt.Fprintf(out, "installed 0 of %d applications%s\n", len(apps), restartSummary(pendingRestarts(unchanged)))
		var plan tui.TerminalPlan
		plan.TrackDocker(ctx, apps)
		return plan.Report(out, nil)
	}
	allApps := apps
	skipped := map[string]bool{}
	run, err := state.StartApplicationRun(ctx, apps, settings)
	if err != nil {
		return err
	}
	defer func() { result = tui.JoinRecordError(result, run.Finish(ctx, result)) }()
	var bootstrapErr error
	var refused int
	for name, approved := range confirmedUpdates(ctx) {
		if !slices.Contains(approved.Effects, dockerRepairEffect) {
			skipped[name] = true
		}
	}
	apps = slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return skipped[app.Name] })
	present := len(skipped)
	var failures []string
	switches := channelSwitchRun{settings: settings}
	defer switches.report(out, repo)
	if len(apps) > 0 {
		bootstrapErr = prepareApplicationInstallers(ctx, provider)
	}
	var plan tui.TerminalPlan
	if bootstrapErr == nil && ctx.Err() == nil {
		plan = planTerminalInstalls(ctx, apps, repo, nil, false)
		if len(skipped) > 0 {
			plan.TrackDocker(ctx, allApps)
		}
		for _, name := range plan.Administrator {
			observe(name, tui.OutcomeAdministratorRequired.Status(), installers.ErrAdministratorRights)
		}
		for _, name := range plan.Waiting {
			observe(name, "not_run", nil)
		}
		defer func() { result = plan.Report(out, result) }()
		apps = plan.Ready
		refused = len(plan.Refused) + len(plan.Administrator)
		present += len(plan.Present)
		for _, failure := range plan.Refused {
			observe(failure.Name, failure.Outcome.Status(), failure.Err)
			if err := run.CompleteApp(ctx, failure.Name, failure.Err); err != nil {
				return err
			}
		}
		for _, name := range plan.Present {
			skipped[name] = true
		}
	}
	ctx = state.WithInstallationAudit(ctx, "plain", struct {
		Apps     []types.CrossPlatformApp
		Settings config.CrossPlatformSettings
	}{apps, settings})
	// Begin every app's audit before the shared batch, so the shared apt-sources,
	// apt-update and install-batch steps are recorded for each target app.
	contexts := make(map[string]context.Context, len(apps))
	finishes := make(map[string]func(error), len(apps))
	var finishMu sync.Mutex
	for _, app := range apps {
		if _, started := contexts[app.Name]; !started {
			contexts[app.Name], finishes[app.Name] = state.BeginApplication(ctx, app.Name, "plain", app)
		}
	}
	ctx = state.WithAuditApplications(ctx, contexts)
	endAudit := func(name string, cause error) {
		finishMu.Lock()
		finish := finishes[name]
		delete(finishes, name)
		finishMu.Unlock()
		if finish != nil {
			finish(cause)
		}
	}
	// Apps the scheduler never started still close their audit.
	defer func() {
		for _, app := range apps {
			endAudit(app.Name, result)
		}
	}()
	if allowChannelSwitch && bootstrapErr == nil && ctx.Err() == nil && len(apps) > 0 {
		if switchErr := switches.prepareChannelSwitches(ctx, out, apps, repo); switchErr != nil {
			var rejected tui.PreparationErrors
			if !errors.As(switchErr, &rejected) {
				return switchErr
			}
			for _, failure := range rejected {
				fmt.Fprintln(out, failure.Err)
				failures = append(failures, failure.Name)
				observe(failure.Name, string(failure.Outcome), failure.Err)
				endAudit(failure.Name, failure.Err)
				if err := run.CompleteApp(ctx, failure.Name, failure.Err); err != nil {
					return err
				}
			}
			refused += len(rejected)
			apps = rejected.Ready(apps)
		}
	}
	var batch tui.PackageBatch
	if bootstrapErr == nil && ctx.Err() == nil && len(apps) > 0 {
		var batchErr error
		batch, batchErr = preparePackageBatch(ctx, apps, repo, settings)
		if batchErr != nil && ctx.Err() == nil {
			// Each app reports its own failure when it installs on its own.
			log.Warn("Batch package preparation failed; installing apps one at a time", "error", batchErr)
		}
	}
	installed, restarts := 0, 0
	source := inventory.ApplicationList(settings)
	var registered []types.CrossPlatformApp
	var mu sync.Mutex
	printLine := func(format string, args ...any) { mu.Lock(); defer mu.Unlock(); fmt.Fprintf(out, format, args...) }
	skip := func(appCtx context.Context, app types.CrossPlatformApp, finish func(error)) error {
		name := app.Name
		_ = state.AuditStep(appCtx, "installation", false, func() error { return nil })
		if tracked, err := repo.GetApp(name); tracked == nil && (err == nil || strings.Contains(err.Error(), "not found")) {
			finish(nil)
			plan.RecordInstalled(name)
			if app.SelectedOption().IsVisualStudio() && installers.TakeRestartRequired(name) {
				printLine("%s\n", tui.RestartMessage(name))
				observe(name, tui.OutcomeRestartNeeded.Status(), nil)
				mu.Lock()
				restarts++
				mu.Unlock()
			} else {
				printLine("skipped %s (already installed)\n", name)
				observe(name, "skipped", nil)
			}
			return nil
		}
		mu.Lock()
		skipped[name] = true
		mu.Unlock()
		return nil
	}
	scheduleErr := scheduler.Run(ctx, scheduler.Applications(apps, func(ctx context.Context, _ int, app types.CrossPlatformApp) error {
		appCtx := state.WithAuditApplication(ctx, app.Name)
		finishAudit := func(cause error) {
			endAudit(app.Name, cause)
			recordErr := run.CompleteApp(ctx, app.Name, cause)
			mu.Lock()
			defer mu.Unlock()
			result = errors.Join(result, recordErr)
		}
		// A resumed run reinstalls apps it finds present, except a Docker the
		// batch kept: installing over it would replace the user's daemon.
		opt := app.SelectedOption()
		keep := !state.IsResuming(ctx) || installers.IsLinuxDockerOption(opt) || opt.SystemRequirements.DockerDesktop
		if bootstrapErr == nil && ctx.Err() == nil && keep && batch.Preinstalled[app.Name] {
			return skip(appCtx, app, finishAudit)
		}
		if batch.BatchInstalled[app.Name] {
			appCtx = installers.WithPackagesInstalled(appCtx, app.Name)
		}
		for provider := range batch.RefreshedProviders {
			appCtx = installers.WithProviderListsRefreshed(appCtx, provider)
		}
		// The batch just installed these packages, so a native check would wrongly skip the lifecycle.
		// A recorded batch error (such as a failed Docker daemon repair) must fail rather than be bypassed.
		if bootstrapErr == nil && ctx.Err() == nil && !state.IsResuming(ctx) && !batch.BatchInstalled[app.Name] && batch.BatchErrors[app.Name] == nil {
			// An unfinished DevEx lifecycle is retried even though the app is tracked.
			if existing, lookupErr := repo.GetApp(app.Name); lookupErr == nil && existing != nil && !tui.LifecycleUnfinished(repo, app.Name) {
				present, queryErr := nativeApplicationInstalled(appCtx, app)
				if errors.Is(queryErr, installers.ErrInstalledCheckTimeout) {
					pluginName := providers.PluginPrefix + app.SelectedOption().Provider
					msg := fmt.Sprintf("Warning: %v; continuing as if %s is not installed", queryErr, app.Name)
					log.Warn(msg, "app", app.Name, "plugin", pluginName)
					installers.WarnUnansweredPluginOnce(plainInstallErrWriter, pluginName, msg)
					present = false
					queryErr = nil
				}
				if queryErr != nil {
					finishAudit(queryErr)
					printLine("failed %s: %v\n", app.Name, queryErr)
					observe(app.Name, "failed", queryErr)
					mu.Lock()
					failures = append(failures, app.Name)
					mu.Unlock()
					return queryErr
				}
				if present {
					return skip(appCtx, app, finishAudit)
				}
			}
		}
		printLine("installing %s...\n", app.Name)
		err := bootstrapErr
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = batch.BatchErrors[app.Name]
		}
		if err == nil {
			err = authorizeApplicationInstall(appCtx, []types.CrossPlatformApp{app}, false)
		}
		if err == nil {
			// Until registration finishes, a rerun must not skip this app as installed.
			settleLifecycle := tui.StartLifecycle(repo, app)
			err = installApplication(appCtx, app, settings, repo)
			settleLifecycle(err)
		}
		if err == nil {
			err = state.AuditStep(appCtx, "registration", true, func() error {
				if regErr := source.Register(appCtx, repo, app, func(recErr error) {
					log.Warn("Could not record the installed version", "app", app.Name, "error", recErr)
				}); regErr != nil {
					return regErr
				}
				return tui.RecordLifecycle(repo, app.Name, true)
			})
		}
		finishAudit(err)
		if err != nil {
			outcome := tui.ChangeFailure(err)
			printLine("%s\n", outcome.FailureMessage(app.Name, err))
			observe(app.Name, outcome.Status(), err)
			mu.Lock()
			failures = append(failures, app.Name)
			mu.Unlock()
			return err
		}
		outcome := tui.InstalledOutcome(app)
		mu.Lock()
		if outcome == tui.OutcomeRestartNeeded {
			restarts++
		}
		installed++
		registered = append(registered, app)
		mu.Unlock()
		if outcome == tui.OutcomeRestartNeeded {
			printLine("%s\n", tui.RestartMessage(app.Name))
		} else {
			printLine("installed %s\n", app.Name)
		}
		plan.RecordInstalled(app.Name)
		observe(app.Name, outcome.Status(), nil)
		return nil
	}), installConcurrency())
	updates := applyPlainUpdates(ctx, repo, settings, tui.InstalledSubset(allApps, skipped))
	updated := reportInstalledUpdates(out, updates, observe)
	for _, u := range updates {
		endAudit(u.Name, u.Err)
		result = errors.Join(result, run.CompleteApp(ctx, u.Name, u.Err), u.Err)
		if u.Err != nil {
			failures = append(failures, u.Name)
		}
	}
	if cleanupErr := tui.RemoveOldStartupLines(ctx, repo, settings, registered, func(line string) {
		printLine("%s\n", line)
	}); cleanupErr != nil {
		log.Warn("Could not remove old startup lines", "error", cleanupErr)
		printLine("Warning: could not remove old startup lines: %v\n", cleanupErr)
	}
	result = errors.Join(result, scheduleErr)
	if ctx.Err() != nil {
		return errors.Join(result, ctx.Err())
	}
	suffix := ""
	if updated > 0 {
		suffix = fmt.Sprintf(", updated %d", updated)
	}
	printLine("installed %d of %d applications%s%s\n", installed, len(apps)+refused+present, suffix, restartSummary(restarts+pendingRestarts(updates)))
	if len(failures) > 0 {
		return errors.Join(result, fmt.Errorf("failed to install applications: %s", strings.Join(failures, ", ")))
	}
	if result == nil && runtime.GOOS == "linux" {
		if declared := declaredSandboxPrerequisites(apps); len(declared) > 0 {
			reportPostInstallSandboxCheck(ctx, plainInstallErrWriter, declared)
		}
	}
	return result
}

func pendingRestarts(updates []tui.InstalledUpdate) int {
	n := 0
	for _, u := range updates {
		if u.Outcome() == tui.OutcomeRestartNeeded {
			n++
		}
	}
	return n
}

func restartSummary(count int) string {
	switch count {
	case 0:
		return ""
	case 1:
		return ", 1 needs a restart"
	default:
		return fmt.Sprintf(", %d need a restart", count)
	}
}

// declaredSandboxPrerequisites returns the lower-case names of the sandbox
// prerequisites the installed applications declare for this platform.
func declaredSandboxPrerequisites(apps []types.CrossPlatformApp) map[string]bool {
	declared := map[string]bool{}
	for _, app := range apps {
		for _, name := range app.SelectedOption().SandboxPrerequisites {
			declared[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	return declared
}

func reportPostInstallSandboxCheck(ctx context.Context, errOut io.Writer, declared map[string]bool) {
	if errOut == nil {
		errOut = os.Stderr
	}
	probe := plainInstallSandboxProbe()
	probe.SocatNotRequired = !declared["socat"]
	report := agentsandbox.Check(ctx, probe)
	if _, err := agentsandbox.SaveReport(report); err != nil {
		log.Warn("Could not record agent sandbox check report", "error", err)
	}
	if report.Status == agentsandbox.StatusOK || report.Status == agentsandbox.StatusUnsupported {
		return
	}
	fmt.Fprintf(errOut, "Warning: Linux agent sandbox check returned %s", report.Status)
	if report.BwrapError != "" {
		fmt.Fprintf(errOut, " (%s)", report.BwrapError)
	}
	fmt.Fprintln(errOut, ". Run `devex agent sandbox` for details.")
	for i, step := range report.Remediation {
		fmt.Fprintf(errOut, "  %d. %s\n", i+1, step)
	}
}

func installConcurrency() int {
	if !viper.IsSet("install-concurrency") {
		return 1
	}
	return viper.GetInt("install-concurrency")
}

func reportInstalledUpdates(out io.Writer, updates []tui.InstalledUpdate, observe installObserver) int {
	updated := 0
	for _, u := range updates {
		printLines(out, u.Lines)
		fmt.Fprintln(out, u.Status())
		status := "skipped"
		switch u.Outcome() {
		case tui.OutcomeRestartNeeded:
			status = tui.OutcomeRestartNeeded.Status()
		case tui.OutcomeCanceled:
			status = "cancelled" // the spelling that MCP reports
		case tui.OutcomeFailed:
			status = "failed"
		case tui.OutcomeUpdated:
			updated++
			status = "installed"
		}
		observe(u.Name, status, u.Err)
	}
	return updated
}
