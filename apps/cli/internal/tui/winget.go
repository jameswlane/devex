package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	wingetProvider = "winget"
	wingetPlugin   = providers.PluginPrefix + wingetProvider
)

// packageQuery asks a provider that takes package names, such as winget,
// whether opt's packages are installed at the scope opt installs them at.
func packageQuery(opt types.InstallOption) (sdk.Request, error) {
	req, err := installers.PackageInstallRequest(opt.Provider, "", opt.Packages(), opt.Flags())
	if err != nil {
		return sdk.Request{}, err
	}
	req.Command = sdk.CommandIsInstalled
	if req.Options.Scope == "" {
		req.Options.Scope = opt.Scope
	}
	return req, nil
}

// providerLists reports whether opt's provider lists its packages at the scope
// opt installs them at, or the app under one of its installed_ids. Another
// installer made that copy and chose its scope, so any scope counts. run sends
// one is-installed request.
func providerLists(opt types.InstallOption, run func(sdk.Request) (sdk.Response, error)) (bool, error) {
	req, err := packageQuery(opt)
	if err != nil {
		return false, err
	}
	resp, err := run(req)
	if err != nil {
		return false, err
	}
	if confirmedPackages(opt.Packages(), resp.Results) {
		return true, nil
	}
	for _, id := range opt.InstalledIDs() {
		other := types.InstallOption{Provider: opt.Provider, Config: types.ProviderConfig([]string{id}, nil)}
		if listed, err := providerLists(other, run); listed || err != nil {
			return listed, err
		}
	}
	return false, nil
}

// installedWingetApps returns the apps that winget lists. Each app is checked
// on its own, so an identifier winget refuses hides no other app, and at most
// four checks run at once.
func installedWingetApps(ctx context.Context, apps []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var warnOnce sync.Once
	slots := make(chan struct{}, 4)
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.Provider != wingetProvider || app.Validate() != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			listed, err := providerLists(opt, func(req sdk.Request) (resp sdk.Response, err error) {
				err = installers.RunInstalledCheck(ctx, wingetPlugin, len(req.Items), func(queryCtx context.Context) error {
					var runErr error
					resp, runErr = runProviderRequest(queryCtx, wingetProvider, req)
					return runErr
				})
				return resp, err
			})
			if errors.Is(err, installers.ErrInstalledCheckTimeout) {
				warnOnce.Do(func() {
					msg := fmt.Sprintf("Warning: %v; continuing as if its applications are not installed", err)
					log.Warn(msg, "plugin", wingetPlugin)
					if warn != nil {
						warn(wingetPlugin, msg)
					}
				})
				return
			}
			if err == nil && listed {
				mu.Lock()
				result[app.Name] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return result
}

// WingetScope returns the scope DevEx passes to winget for opt, user or
// machine, or "" when opt leaves the choice to winget or uses another provider.
func WingetScope(opt types.InstallOption) string {
	if opt.Provider != wingetProvider {
		return ""
	}
	scope := installScope(opt)
	if scope == string(sdk.ScopeSystem) {
		return "machine"
	}
	return scope
}

// PreviewPlugins returns plugins with a stand-in for a missing winget plugin,
// which a dry run doesn't download. The scope passed to winget alone decides
// which terminal an install needs, so a preview can still show it.
func PreviewPlugins(plugins map[string]sdk.PluginMetadata) map[string]sdk.PluginMetadata {
	if plugins[wingetPlugin].HasCommand(sdk.CommandInstall) {
		return plugins
	}
	preview := make(map[string]sdk.PluginMetadata, len(plugins)+1)
	maps.Copy(preview, plugins)
	preview[wingetPlugin] = sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Commands: []sdk.PluginCommand{{
		Name:      sdk.CommandInstall,
		Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		ScopePrivileges: map[string]*sdk.OperationPrivilege{
			"user":    {Scope: sdk.ScopeUser},
			"machine": {Scope: sdk.ScopeSystem},
			"system":  {Scope: sdk.ScopeSystem},
		},
	}}}}
	return preview
}

// BinaryPresent reports whether opt's executable is on this host. It also finds
// a mise that winget installed after this terminal started, whose folder is not
// on PATH here yet.
func BinaryPresent(opt types.InstallOption) bool {
	return presence.BinaryInstalled(opt) || (opt.InstalledBinary() == "mise" && wingetMisePresent())
}

// wingetMisePresent looks for mise.exe exactly where the mise plugin does: in
// winget's Links, or in the package's own folder when winget made no link. A
// copy only one of them finds would leave mise out of the plan and then fail.
func wingetMisePresent() bool {
	local := os.Getenv("LOCALAPPDATA")
	if types.CatalogOS() != "windows" || local == "" {
		return false
	}
	winget := filepath.Join(local, "Microsoft", "WinGet")
	packages, _ := filepath.Glob(filepath.Join(winget, "Packages", "jdx.mise_*", "mise", "bin"))
	for _, dir := range append(packages, filepath.Join(winget, "Links")) {
		if info, err := os.Stat(filepath.Join(dir, "mise.exe")); err == nil && !info.IsDir() { //nolint:gosec // G703: only checks for a file under the user's own LOCALAPPDATA
			return true
		}
	}
	return false
}
