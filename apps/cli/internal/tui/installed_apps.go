package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// runProviderRequest dispatches a structured protocol v2 request to a provider
// plugin; tests replace it.
var runProviderRequest = installers.RunProviderRequest

type unansweredPluginWarning struct {
	key     string
	message string
}

type installedCheckResult struct {
	paths     map[installers.BatchPath][]string
	installed map[string]bool
	warnings  []unansweredPluginWarning
}

// resolveAndCheckInstalled resolves provider plugins (installing any missing
// one so its item schema is visible) and runs the installed-state check once.
func resolveAndCheckInstalled(ctx context.Context, apps []types.CrossPlatformApp) installedCheckResult {
	paths := batchProviders(ctx, apps)
	var (
		warnings []unansweredPluginWarning
		mu       sync.Mutex
		seen     = make(map[string]bool)
	)
	installed := installedApps(ctx, apps, func(key, msg string) {
		// Printed before the full-screen view opens, the warning is still there
		// after it closes. The installer's log shows it too.
		if strings.HasPrefix(key, wingetPlugin+":") {
			installers.WarnUnansweredPluginOnce(tuiErrWriter, key, msg)
		}
		mu.Lock()
		defer mu.Unlock()
		if seen[key] {
			return
		}
		seen[key] = true
		warnings = append(warnings, unansweredPluginWarning{key: key, message: msg})
	})
	return installedCheckResult{
		paths:     paths,
		installed: installed,
		warnings:  warnings,
	}
}

// Configured reports whether DevEx has applied a config option of app. Nothing
// else on the host can tell, so the program it configures doesn't count.
func Configured(repo types.Repository, app types.CrossPlatformApp) bool {
	opt := app.SelectedOption()
	return opt.Provider == types.InstallMethodConfig && !opt.Verify.RecheckConfig && CanUpdateInstalled(repo, app)
}

func markConfigured(repo types.Repository, apps []types.CrossPlatformApp, installed map[string]bool) {
	for _, app := range apps {
		if Configured(repo, app) {
			installed[app.Name] = true
		}
	}
}

// installedProviderApps checks installed state for all apps targeting provider
// with one plugin is-installed request per install scope, so a copy at another
// scope does not count. Failed or unavailable probes are
// conservatively left out of the returned map.
func installedProviderApps(ctx context.Context, provider string, apps []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	var scopes []string
	targets := make(map[string][]types.CrossPlatformApp)
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.Provider != provider || installers.IsLinuxDockerOption(opt) || app.Validate() != nil {
			continue
		}
		if len(opt.Config) == 0 {
			continue
		}
		if _, ok := targets[opt.Scope]; !ok {
			scopes = append(scopes, opt.Scope)
		}
		targets[opt.Scope] = append(targets[opt.Scope], app)
	}
	for _, scope := range scopes {
		for name := range installedAtScope(ctx, provider, scope, targets[scope], warn) {
			result[name] = true
		}
	}
	return result
}

func installedAtScope(ctx context.Context, provider, scope string, targets []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	req, err := installers.BuildProviderRequest(sdk.CommandIsInstalled, targets)
	if err != nil {
		return result
	}
	req.Options.Scope = scope
	pluginName := providers.PluginPrefix + provider
	var resp sdk.Response
	err = installers.RunInstalledCheck(ctx, pluginName, len(targets), func(queryCtx context.Context) error {
		var runErr error
		resp, runErr = runProviderRequest(queryCtx, provider, req)
		return runErr
	})
	if errors.Is(err, installers.ErrInstalledCheckTimeout) {
		msg := fmt.Sprintf("Warning: %v; continuing as if its applications are not installed", err)
		log.Warn(msg, "plugin", pluginName)
		if warn != nil {
			warn(pluginName, msg)
		}
		return result
	}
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
// An app counts as installed when its declared binary is found or its provider says
// so. Provider-backed package managers use one plugin query, winget one per app, and
// flatpak at most four concurrent probes. Unknown managers and failed probes are
// conservatively left in the install plan.
func InstalledApps(ctx context.Context, apps []types.CrossPlatformApp) map[string]bool {
	return installedApps(ctx, apps, nil)
}

func installedApps(ctx context.Context, apps []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	var (
		dockerChecked   bool
		dockerSatisfied bool
		// Apps whose binary isn't found are left to their provider's own check:
		// the binary may be off PATH, or have this name on another platform only.
		unresolved []types.CrossPlatformApp
	)
	for _, app := range apps {
		opt := app.SelectedOption()
		if installers.IsLinuxDockerOption(opt) {
			if !dockerChecked {
				satisfied, known := installers.DockerReady(ctx)
				dockerSatisfied = known && satisfied
				dockerChecked = true
			}
			if dockerSatisfied {
				result[app.Name] = true
			}
			continue
		}
		if homebrew.IsApp(app.Name) {
			if homebrew.Present() { // also when its own script installed it, which no package tells
				result[app.Name] = true
			}
			continue
		}
		if BinaryPresent(opt) {
			result[app.Name] = true
			continue
		}
		if opt.Provider == "brew" && !homebrew.Present() {
			continue // nothing can come from it, and the plan says it is missing
		}
		unresolved = append(unresolved, app)
	}
	for _, provider := range structuredProviders(ctx, unresolved) {
		if provider == wingetProvider {
			// Checked per app below, so one app's options cannot fail the rest
			// and a missing Visual Studio component stays visible.
			continue
		}
		for name := range installedProviderApps(ctx, provider, unresolved, warn) {
			result[name] = true
		}
	}
	for name := range installedWingetApps(ctx, unresolved, warn) {
		result[name] = true
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, app := range unresolved {
		opt := app.SelectedOption()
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
			args := []string{"info"}
			if opt.Scope != "" {
				args = append(args, "--"+opt.Scope)
			}
			for _, pkg := range request.Packages {
				err := installers.RunInstalledCheck(ctx, "", 1, func(queryCtx context.Context) error {
					cmd := exec.CommandContext(queryCtx, "flatpak", append(slices.Clone(args), pkg)...) //nolint:gosec // fixed manager names and argv, no shell
					cmd.WaitDelay = time.Second
					return cmd.Run()
				})
				if errors.Is(err, installers.ErrInstalledCheckTimeout) {
					msg := fmt.Sprintf("Warning: flatpak info for %s did not answer within %s; continuing as if %s is not installed", pkg, installers.InstalledCheckTimeout(1), app.Name)
					log.Warn(msg, "app", app.Name, "package", pkg)
					if warn != nil {
						warn("flatpak", msg)
					}
					return
				}
				if err != nil {
					return
				}
			}
			mu.Lock()
			result[app.Name] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	return result
}
