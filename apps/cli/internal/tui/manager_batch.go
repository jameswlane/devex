package tui

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var batchIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+/@:-]*$`)

// policyBatchable keeps apps the organization policy denies out of shared
// package transactions; each is then refused by its own install. Without a
// required plan approval nothing is batched.
func policyBatchable(ctx context.Context, apps []types.CrossPlatformApp, homeDir string) ([]types.CrossPlatformApp, error) {
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil || policy == nil {
		return apps, err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return nil, err
	}
	allowed := make([]types.CrossPlatformApp, 0, len(apps))
	for _, app := range apps {
		if policy.CheckApp(app) == nil {
			allowed = append(allowed, app)
		}
	}
	return allowed, nil
}

// lifecycleUnfinished reads the app's lifecycle marker under the repository lock.
func (si *StreamingInstaller) lifecycleUnfinished(name string) bool {
	si.repoMutex.Lock()
	defer si.repoMutex.Unlock()
	return LifecycleUnfinished(si.repo, name)
}

func hasSchedulingBarrier(apps []types.CrossPlatformApp) bool {
	for _, app := range apps {
		opt := app.SelectedOption()
		if len(opt.DependsOn)+len(app.Conflicts)+len(opt.Hooks.PreInstall)+len(opt.ConfigFiles)+len(opt.Themes) > 0 {
			return true
		}
	}
	return false
}

// providerBatchEligibility partitions provider candidates into apps eligible
// for a combined batch install and apps that must keep per-app scheduling.
//
// An app joins the combined batch when:
//   - it has no pre-install hooks (app or option level) and no conflicts with any
//     app in the run; and
//   - every app it depends on (app or option level, transitively) that is in
//     this run is either already installed or is also a batch member.
//
// Config files, themes, and post-install hooks do not block batching; they
// still run in each app's own lifecycle after the batch.
func providerBatchEligibility(allApps, candidates []types.CrossPlatformApp, preinstalled map[string]bool) (batchApps, perAppApps []types.CrossPlatformApp) {
	runNames := make(map[string]string, len(allApps)*2)
	for _, app := range allApps {
		if norm := strings.ToLower(strings.TrimSpace(app.Name)); norm != "" {
			runNames[norm] = app.Name
		}
	}
	for _, app := range allApps {
		cmd := strings.ToLower(strings.TrimSpace(app.SelectedOption().InstallCommand()))
		if cmd != "" {
			if _, taken := runNames[cmd]; !taken {
				runNames[cmd] = app.Name
			}
		}
	}

	hasRunConflict := make(map[string]bool)
	inRunDeps := make(map[string][]string, len(allApps))
	for _, app := range allApps {
		opt := app.SelectedOption()
		for _, conflict := range app.Conflicts {
			if target, ok := runNames[strings.ToLower(strings.TrimSpace(conflict))]; ok && target != app.Name {
				hasRunConflict[app.Name] = true
				hasRunConflict[target] = true
			}
		}
		seenDep := make(map[string]bool)
		addDeps := func(deps []string) {
			for _, dep := range deps {
				if target, ok := runNames[strings.ToLower(strings.TrimSpace(dep))]; ok && target != app.Name && !seenDep[target] {
					seenDep[target] = true
					inRunDeps[app.Name] = append(inRunDeps[app.Name], target)
				}
			}
		}
		addDeps(app.DependsOn)
		addDeps(opt.DependsOn)
	}

	eligible := make(map[string]bool, len(candidates))
	for _, app := range candidates {
		opt := app.SelectedOption()
		if len(app.Hooks.PreInstall) > 0 || len(opt.Hooks.PreInstall) > 0 || hasRunConflict[app.Name] {
			continue
		}
		eligible[app.Name] = true
	}

	// Fixed-point pruning: disqualify any app with an in-run dependency that is
	// neither already installed nor itself eligible for the batch.
	for {
		changed := false
		for name := range eligible {
			for _, dep := range inRunDeps[name] {
				if !preinstalled[dep] && !eligible[dep] {
					delete(eligible, name)
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}

	for _, app := range candidates {
		if eligible[app.Name] {
			batchApps = append(batchApps, app)
		} else {
			perAppApps = append(perAppApps, app)
		}
	}
	return batchApps, perAppApps
}

func marshalRequestSettings(settings map[string]any) ([]byte, error) {
	return sdk.MarshalSettings(settings)
}

func hasSourceMutation(resp sdk.Response) bool {
	for _, res := range resp.Results {
		if res.Status == sdk.StatusFailed {
			continue
		}
		for _, ch := range res.Changes {
			if ch.Action == "created" || ch.Action == "updated" {
				return true
			}
		}
	}
	return false
}

func sharedRefreshError(resp sdk.Response) error {
	for _, res := range resp.Results {
		if res.Status == sdk.StatusFailed && strings.Contains(res.Error, "failed to update package lists") {
			return errors.New(res.Error)
		}
	}
	return nil
}

// prepareProviderBatch prepares sources, refreshes package lists at most once,
// and installs all batch-eligible provider apps in one combined plugin call.
// Per-app source or refresh failures are recorded on si.batch so the remaining
// apps still run across TUI, plain install, and automated setup.
func (si *StreamingInstaller) prepareProviderBatch(ctx context.Context, allApps, allowedApps []types.CrossPlatformApp, provider string) error {
	var candidates []types.CrossPlatformApp
	for _, app := range allowedApps {
		opt := app.SelectedOption()
		if opt.Provider != provider || si.batch.has(si.batch.preinstalled, app.Name) {
			continue
		}
		if app.Validate() != nil || len(opt.Config) == 0 {
			continue
		}
		if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { si.sendLog("INFO", message) }); err != nil {
			continue
		}
		candidates = append(candidates, app)
	}
	if len(candidates) == 0 {
		return nil
	}
	if err := AuthorizeInstallation(ctx, candidates, false); err != nil {
		return err
	}

	si.batch.mu.Lock()
	preinstalledSnapshot := copySet(si.batch.preinstalled)
	si.batch.mu.Unlock()

	batchApps, perAppApps := providerBatchEligibility(allApps, candidates, preinstalledSnapshot)

	// Collect per-app (ineligible) apps that declare third-party sources.
	var perAppWithSources []types.CrossPlatformApp
	var perAppSourceTargets []string
	for _, app := range perAppApps {
		if app.SelectedOption().HasProviderSources() {
			perAppWithSources = append(perAppWithSources, app)
			perAppSourceTargets = append(perAppSourceTargets, app.Name)
		}
	}

	// Case A: No batch-eligible apps (all apt apps stay per-app).
	// Prepare sources via add-repository (which refreshes once), or run one
	// up-front `update` if no app declares sources, then mark the provider
	// refreshed so every later per-app install sends skip_update: true.
	if len(batchApps) == 0 {
		refreshed := false
		if len(perAppWithSources) > 0 {
			req, err := installers.BuildProviderRequest("add-repository", perAppWithSources)
			if err != nil {
				return err
			}
			var resp sdk.Response
			runErr := state.AuditTargetsStep(ctx, perAppSourceTargets, "provider-sources", func() error {
				var callErr error
				resp, callErr = runProviderRequest(ctx, provider, req)
				return callErr
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			anySucceeded := false
			for _, res := range resp.Results {
				if res.Status == sdk.StatusFailed {
					itemErr := errors.New(res.Error)
					if res.Error == "" {
						itemErr = fmt.Errorf("failed to prepare %s sources for %s", provider, res.Item)
					}
					si.batch.setError(res.Item, itemErr)
				} else {
					anySucceeded = true
				}
			}
			if len(resp.Results) == 0 && runErr != nil {
				for _, app := range perAppWithSources {
					si.batch.setError(app.Name, runErr)
				}
			}
			if anySucceeded {
				refreshed = true
				si.batch.mark(&si.batch.refreshedProviders, provider)
			} else if refreshErr := sharedRefreshError(resp); refreshErr != nil {
				for _, app := range perAppApps {
					if si.batch.errorFor(app.Name) == nil {
						si.batch.setError(app.Name, refreshErr)
					}
				}
				return nil
			}
		}

		// If no sources ran a refresh (either nothing had sources, or every
		// sourced app failed before reaching update while unsourced per-app
		// apps still need to install), run one up-front `update`.
		var remainingUnfailed []types.CrossPlatformApp
		for _, app := range perAppApps {
			if si.batch.errorFor(app.Name) == nil {
				remainingUnfailed = append(remainingUnfailed, app)
			}
		}
		if !refreshed && len(remainingUnfailed) > 0 {
			updateTargets := make([]string, len(remainingUnfailed))
			for i, app := range remainingUnfailed {
				updateTargets[i] = app.Name
			}
			updateReq := sdk.NewRequest("update")
			updateErr := state.AuditTargetsStep(ctx, updateTargets, "provider-update", func() error {
				_, callErr := runProviderRequest(ctx, provider, updateReq)
				return callErr
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if updateErr != nil {
				for _, app := range remainingUnfailed {
					si.batch.setError(app.Name, updateErr)
				}
				return nil
			}
			si.batch.mark(&si.batch.refreshedProviders, provider)
		}
		return nil
	}

	// Case B: There are batch-eligible apps (and possibly also per-app apps).
	// If any per-app app declares sources, write them first with skip_update: true
	// so the combined batch install performs the single apt-get update for all apps.
	perAppSourcesChanged := false
	if len(perAppWithSources) > 0 {
		srcReq, err := installers.BuildProviderRequest("add-repository", perAppWithSources)
		if err != nil {
			return err
		}
		settingsRaw, err := marshalRequestSettings(map[string]any{"skip_update": true})
		if err != nil {
			return err
		}
		srcReq.Settings = settingsRaw
		var srcResp sdk.Response
		srcRunErr := state.AuditTargetsStep(ctx, perAppSourceTargets, "provider-sources", func() error {
			var callErr error
			srcResp, callErr = runProviderRequest(ctx, provider, srcReq)
			return callErr
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, res := range srcResp.Results {
			if res.Status == sdk.StatusFailed {
				itemErr := errors.New(res.Error)
				if res.Error == "" {
					itemErr = fmt.Errorf("failed to prepare %s sources for %s", provider, res.Item)
				}
				si.batch.setError(res.Item, itemErr)
			}
		}
		if len(srcResp.Results) == 0 && srcRunErr != nil {
			for _, app := range perAppWithSources {
				si.batch.setError(app.Name, srcRunErr)
			}
		}
		perAppSourcesChanged = hasSourceMutation(srcResp)
	}

	targets := make([]string, 0, len(batchApps))
	wasUnfinished := make(map[string]bool, len(batchApps))
	for _, app := range batchApps {
		targets = append(targets, app.Name)
		wasUnfinished[app.Name] = si.lifecycleUnfinished(app.Name)
	}
	if si.program != nil {
		for i, app := range allApps {
			for _, batched := range batchApps {
				if app.Name == batched.Name {
					si.program.Send(AppStartedMsg{AppName: app.Name, AppIndex: i})
					break
				}
			}
		}
	}
	for _, name := range targets {
		si.recordLifecycle(name, false)
	}
	req, err := installers.BuildProviderRequest(sdk.CommandInstall, batchApps)
	if err != nil {
		return err
	}
	if perAppSourcesChanged {
		settingsRaw, marshalErr := marshalRequestSettings(map[string]any{"update": true})
		if marshalErr != nil {
			return marshalErr
		}
		req.Settings = settingsRaw
	}
	si.sendLog("INFO", fmt.Sprintf("Installing %d %s applications in one transaction...", len(batchApps), provider))
	var resp sdk.Response
	runErr := state.AuditTargetsStep(ctx, targets, "install-batch", func() error {
		var callErr error
		resp, callErr = runProviderRequest(ctx, provider, req)
		return callErr
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(resp.Results) == 0 && runErr != nil {
		si.sendLog("WARN", fmt.Sprintf("Batch %s install failed; installing apps one at a time: %v", provider, runErr))
		// The call may have written sources before it failed, and the per-app
		// sources above were written without a refresh, so the apps that now
		// install one at a time need the run's single refresh first.
		si.refreshProviderOnce(ctx, provider, append(append([]types.CrossPlatformApp{}, batchApps...), perAppApps...))
		return nil
	}
	for _, res := range resp.Results {
		switch res.Status {
		case sdk.StatusInstalled:
			si.batch.mark(&si.batch.batchInstalled, res.Item)
		case sdk.StatusAlreadyInstalled:
			if wasUnfinished[res.Item] {
				si.batch.mark(&si.batch.batchInstalled, res.Item)
			} else {
				si.recordLifecycle(res.Item, true)
				si.batch.mark(&si.batch.preinstalled, res.Item)
			}
		case sdk.StatusFailed:
			msg := strings.TrimSpace(res.Error)
			if msg == "" {
				msg = fmt.Sprintf("batch %s install failed for %s", provider, res.Item)
			}
			si.batch.setError(res.Item, errors.New(msg))
		}
	}
	// The batch reached apt-get install (or found everything installed), so the
	// lists are current unless the shared refresh itself failed.
	if refreshErr := sharedRefreshError(resp); refreshErr != nil {
		for _, app := range perAppApps {
			if si.batch.errorFor(app.Name) == nil {
				si.batch.setError(app.Name, refreshErr)
			}
		}
	} else {
		si.batch.mark(&si.batch.refreshedProviders, provider)
	}
	return nil
}

// refreshProviderOnce runs the provider's update command once for apps that
// will install one at a time, and marks the provider refreshed so their own
// installs skip the update. A failed refresh fails every app that has no
// error yet, because installing from stale lists could ignore their sources.
func (si *StreamingInstaller) refreshProviderOnce(ctx context.Context, provider string, apps []types.CrossPlatformApp) {
	var targets []string
	for _, app := range apps {
		if si.batch.errorFor(app.Name) == nil {
			targets = append(targets, app.Name)
		}
	}
	if len(targets) == 0 {
		return
	}
	updateErr := state.AuditTargetsStep(ctx, targets, "provider-update", func() error {
		_, callErr := runProviderRequest(ctx, provider, sdk.NewRequest("update"))
		return callErr
	})
	if ctx.Err() != nil {
		return
	}
	if updateErr != nil {
		for _, name := range targets {
			si.batch.setError(name, updateErr)
		}
		return
	}
	si.batch.mark(&si.batch.refreshedProviders, provider)
}

// preparePackageRun batches provider requests using per-app eligibility for apt
// and the existing scheduling barrier check for mise/flatpak. The normal
// lifecycle still runs each app's config files, themes, and post-install hooks.
func (si *StreamingInstaller) preparePackageRun(ctx context.Context, allApps, allowedApps []types.CrossPlatformApp, homeDir string) error {
	for name := range InstalledApps(ctx, allowedApps) {
		if !si.lifecycleUnfinished(name) {
			si.batch.mark(&si.batch.preinstalled, name)
		}
	}
	if err := si.prepareProviderBatch(ctx, allApps, allowedApps, "apt"); err != nil {
		return err
	}
	if hasSchedulingBarrier(allApps) {
		return nil
	}
	for _, manager := range []string{"mise", "flatpak"} {
		var group []types.CrossPlatformApp
		var packages, targets []string
		for _, app := range allowedApps {
			opt := app.SelectedOption()
			if opt.Provider != manager || si.batch.has(si.batch.preinstalled, app.Name) {
				continue
			}
			request, err := opt.ResolvePackages()
			if err != nil || len(request.Packages) == 0 || len(request.Options) > 0 {
				continue
			}
			safe := true
			for _, pkg := range request.Packages {
				safe = safe && batchIdentifier.MatchString(pkg)
			}
			if !safe || app.Validate() != nil {
				continue
			}
			if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { si.sendLog("INFO", message) }); err != nil {
				continue
			}
			group = append(group, app)
			targets = append(targets, app.Name)
			packages = append(packages, request.Packages...)
		}
		if len(group) < 2 {
			continue
		}
		// An approval can expire during an earlier batch; none starts after.
		policy, err := security.LoadOrgPolicy(homeDir)
		if err != nil {
			return err
		}
		if err := policy.CheckApproval(ctx); err != nil {
			return err
		}
		if err := AuthorizeInstallation(ctx, group, false); err != nil {
			return err
		}
		for _, name := range targets {
			si.recordLifecycle(name, false)
		}
		opt := group[0].SelectedOption().WithPackages(packages)
		joined := strings.Join(packages, " ")
		err = state.AuditTargetsStep(ctx, targets, "install-batch", func() error {
			if manager == "mise" {
				return si.executeMiseInstall(ctx, group[0], &opt, joined)
			}
			return si.executePackageManagerInstall(ctx, group[0], &opt, joined)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			si.sendLog("WARN", fmt.Sprintf("Batch %s install failed; falling back to individual apps: %v", manager, err))
			continue
		}
		for _, app := range group {
			si.batch.mark(&si.batch.batchInstalled, app.Name)
		}
	}
	return nil
}
