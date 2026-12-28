package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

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

// installedWingetApps returns the apps whose packages winget lists. Each app is
// its own request, so an identifier winget refuses hides no other app.
func installedWingetApps(ctx context.Context, apps []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.Provider != wingetProvider || app.Validate() != nil {
			continue
		}
		req, err := packageQuery(opt)
		if err != nil {
			continue
		}
		var resp sdk.Response
		err = installers.RunInstalledCheck(ctx, wingetPlugin, len(req.Items), func(queryCtx context.Context) error {
			var runErr error
			resp, runErr = runProviderRequest(queryCtx, wingetProvider, req)
			return runErr
		})
		if errors.Is(err, installers.ErrInstalledCheckTimeout) {
			msg := fmt.Sprintf("Warning: %v; continuing as if its applications are not installed", err)
			log.Warn(msg, "plugin", wingetPlugin)
			if warn != nil {
				warn(wingetPlugin, msg)
			}
			return result
		}
		if err == nil && confirmedPackages(opt.Packages(), resp.Results) {
			result[app.Name] = true
		}
	}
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
		Name: sdk.CommandInstall,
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

// wingetMisePresent looks where winget puts mise.exe, as the mise plugin does:
// in Links, or in the package's own folder when winget could not create a link.
func wingetMisePresent() bool {
	local := os.Getenv("LOCALAPPDATA")
	if types.CatalogOS() != "windows" || local == "" {
		return false
	}
	root := filepath.Join(local, "Microsoft", "WinGet")
	dirs := []string{filepath.Join(root, "Links")}
	// Not a glob: the profile path may contain [ or ].
	packages, _ := os.ReadDir(filepath.Join(root, "Packages"))
	for _, pkg := range packages {
		if strings.HasPrefix(strings.ToLower(pkg.Name()), "jdx.mise_") {
			dirs = append(dirs, filepath.Join(root, "Packages", pkg.Name(), "mise", "bin"))
		}
	}
	for _, dir := range dirs {
		if info, err := os.Stat(filepath.Join(dir, "mise.exe")); err == nil && info.Mode().IsRegular() { //nolint:gosec // G703: only checks for a file under the user's own LOCALAPPDATA
			return true
		}
	}
	return false
}
