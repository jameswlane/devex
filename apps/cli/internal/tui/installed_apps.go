package tui

import (
	"context"
	"os/exec"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// runProviderRequest dispatches a structured protocol v2 request to a provider
// plugin; tests replace it.
var runProviderRequest = installers.RunProviderRequest

// installedProviderApps checks installed state for all apps targeting provider
// in a single plugin is-installed request. Failed or unavailable probes are
// conservatively left out of the returned map.
func installedProviderApps(ctx context.Context, provider string, apps []types.CrossPlatformApp) map[string]bool {
	result := make(map[string]bool)
	var targets []types.CrossPlatformApp
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.Provider != provider || opt.Verify.Binary != "" || installers.IsLinuxDockerOption(opt) || app.Validate() != nil {
			continue
		}
		if len(opt.Config) == 0 {
			continue
		}
		targets = append(targets, app)
	}
	if len(targets) == 0 {
		return result
	}
	req, err := installers.BuildProviderRequest(sdk.CommandIsInstalled, targets)
	if err != nil {
		return result
	}
	resp, err := runProviderRequest(ctx, provider, req)
	if err != nil && len(resp.Results) == 0 {
		return result
	}
	for _, res := range resp.Results {
		if res.Status == sdk.StatusInstalled && res.Item != "" {
			result[res.Item] = true
		}
	}
	return result
}

// InstalledApps checks native package state before setup confirmation and execution.
// Provider-backed package managers use one plugin query; other supported managers
// use at most four concurrent probes. Unknown managers and failed probes are
// conservatively left in the install plan.
func InstalledApps(ctx context.Context, apps []types.CrossPlatformApp) map[string]bool {
	result := make(map[string]bool)
	for _, provider := range structuredProviders(ctx, apps) {
		for name := range installedProviderApps(ctx, provider, apps) {
			result[name] = true
		}
	}
	var (
		dockerChecked   bool
		dockerSatisfied bool
	)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, app := range apps {
		opt := app.SelectedOption()
		if installers.IsLinuxDockerOption(opt) {
			if !dockerChecked {
				satisfied, known := installers.DockerReady(ctx)
				dockerSatisfied = known && satisfied
				dockerChecked = true
			}
			if dockerSatisfied {
				mu.Lock()
				result[app.Name] = true
				mu.Unlock()
			}
			continue
		}
		if opt.InstalledBinary() != "" {
			if presence.BinaryInstalled(opt) {
				mu.Lock()
				result[app.Name] = true
				mu.Unlock()
			}
			continue
		}
		if opt.Provider != "flatpak" {
			continue
		}
		request, err := opt.ResolvePackages()
		if err != nil || len(request.Packages) == 0 || len(request.Options) > 0 {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return result
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			for _, pkg := range request.Packages {
				if exec.CommandContext(ctx, "flatpak", "info", pkg).Run() != nil {
					return
				} //nolint:gosec // fixed manager names and argv, no shell
			}
			mu.Lock()
			result[app.Name] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	return result
}
