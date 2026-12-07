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

// prepareProviderBatch batches apps handled by a protocol v2 provider plugin.
// Without a scheduling barrier it sends one install request carrying all
// eligible items and maps per-item results back into si.batch. When a barrier
// requires per-app scheduler ordering, it prepares declared provider sources in
// one add-repository request (which refreshes lists once) and lets each app
// install individually through the plugin without refreshing again.
func (si *StreamingInstaller) prepareProviderBatch(ctx context.Context, apps []types.CrossPlatformApp, provider string, barrier bool) error {
	var candidates []types.CrossPlatformApp
	for _, app := range apps {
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

	if barrier {
		var withSources []types.CrossPlatformApp
		var targets []string
		for _, app := range candidates {
			if app.SelectedOption().HasProviderSources() {
				withSources = append(withSources, app)
				targets = append(targets, app.Name)
			}
		}
		if len(withSources) == 0 {
			return nil
		}
		req, err := installers.BuildProviderRequest("add-repository", withSources)
		if err != nil {
			return err
		}
		var resp sdk.Response
		runErr := state.AuditTargetsStep(ctx, targets, "provider-sources", func() error {
			var callErr error
			resp, callErr = runProviderRequest(ctx, provider, req)
			return callErr
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var failedErrs []error
		for _, res := range resp.Results {
			if res.Status == sdk.StatusFailed {
				itemErr := errors.New(res.Error)
				if res.Error == "" {
					itemErr = fmt.Errorf("failed to prepare %s sources for %s", provider, res.Item)
				}
				si.batch.setError(res.Item, itemErr)
				failedErrs = append(failedErrs, itemErr)
			}
		}
		if len(failedErrs) > 0 {
			return errors.Join(failedErrs...)
		}
		return runErr
	}

	targets := make([]string, 0, len(candidates))
	wasUnfinished := make(map[string]bool, len(candidates))
	for _, app := range candidates {
		targets = append(targets, app.Name)
		wasUnfinished[app.Name] = si.lifecycleUnfinished(app.Name)
	}
	if si.program != nil {
		for i, app := range apps {
			for _, batched := range candidates {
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
	req, err := installers.BuildProviderRequest(sdk.CommandInstall, candidates)
	if err != nil {
		return err
	}
	si.sendLog("INFO", fmt.Sprintf("Installing %d %s applications in one transaction...", len(candidates), provider))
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
	return nil
}

// preparePackageRun batches simple native requests without crossing dependency
// or pre-install barriers. The normal lifecycle still runs each app's hooks.
func (si *StreamingInstaller) preparePackageRun(ctx context.Context, apps []types.CrossPlatformApp, homeDir string) error {
	for name := range InstalledApps(ctx, apps) {
		if !si.lifecycleUnfinished(name) {
			si.batch.mark(&si.batch.preinstalled, name)
		}
	}
	barrier := hasSchedulingBarrier(apps)
	if err := si.prepareProviderBatch(ctx, apps, "apt", barrier); err != nil {
		return err
	}
	if barrier {
		return nil
	}
	for _, manager := range []string{"mise", "flatpak"} {
		var group []types.CrossPlatformApp
		var packages, targets []string
		for _, app := range apps {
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
