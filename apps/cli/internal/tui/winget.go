package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

const (
	wingetProvider = "winget"
	wingetPlugin   = providers.PluginPrefix + wingetProvider
)

// packageQuery asks a provider that takes package names, such as winget,
// whether opt's packages are installed at the scope opt installs them at.
func packageQuery(opt types.InstallOption) (sdk.Request, error) {
	if pkgs := opt.Packages(); len(pkgs) > 0 && opt.IsVisualStudio() {
		req := sdk.NewRequest(sdk.CommandIsInstalled)
		// The schema gate may update a stale plugin only during a live install.
		req.Options.DryRun = viper.GetBool("dry-run")
		req.Options.Scope = opt.Scope
		raw, err := installers.BuildProviderItem(pkgs[0], opt.Config)
		if err == nil {
			req.Items = append(req.Items, raw)
		}
		return req, err
	}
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
	if opt.IsVisualStudio() {
		// A copy listed by package ID alone cannot confirm provider requirements.
		return false, nil
	}
	for _, id := range opt.InstalledIDs() {
		other := types.InstallOption{Provider: opt.Provider, Config: types.ProviderConfig([]string{id}, nil)}
		if listed, err := providerLists(other, run); listed || err != nil {
			return listed, err
		}
	}
	return false, nil
}

// listedByProvider keeps retries under the original request deadline. The
// winget HRESULT crosses the plugin protocol as text, not an exit error.
func listedByProvider(ctx context.Context, opt types.InstallOption, plugin string, run func(context.Context, sdk.Request) (sdk.Response, error)) (bool, error) {
	return providerLists(opt, func(req sdk.Request) (resp sdk.Response, err error) {
		err = installers.RunInstalledCheck(ctx, plugin, len(req.Items), func(check context.Context) error {
			var runErr error
			resp, runErr = installers.RunInstalledQuery(check, plugin, func() (sdk.Response, error) {
				return run(check, req)
			})
			return runErr
		})
		return resp, err
	})
}

type checkWarningsKey struct{}

// WithCheckWarnings captures warnings for setup's confirmation screen, which
// redraws over stderr. Checks for different applications can run concurrently.
func WithCheckWarnings(ctx context.Context, warnings map[string]string) context.Context {
	return context.WithValue(ctx, checkWarningsKey{}, warnings)
}

func warnWingetCheck(ctx context.Context, name string, err error, warn func(string, string)) {
	key, msg := installers.WingetCheckWarning(name, err)
	reportWingetCheck(ctx, key, msg, warn)
}

// The check runs silently, so carry a pending restart into the same visible
// output as other check notices, including setup's confirmation screen.
func reportWingetRestart(ctx context.Context, app types.CrossPlatformApp, resp sdk.Response, warn func(string, string)) {
	name := app.Name
	if app.SelectedOption().IsVisualStudio() {
		installers.NoteStudioCheck(name, resp)
	}
	for _, result := range resp.Results {
		var data struct {
			Restart bool `json:"restart_required"`
		}
		if len(result.Data) > 0 && json.Unmarshal(result.Data, &data) == nil && data.Restart {
			reportWingetCheck(ctx, wingetPlugin+":"+name, fmt.Sprintf("Notice: Restart Windows to finish changes to %s.", name), warn)
		}
	}
}

func reportWingetCheck(ctx context.Context, key, msg string, warn func(string, string)) {
	if warnings, ok := ctx.Value(checkWarningsKey{}).(map[string]string); ok {
		warnings[strings.TrimPrefix(key, wingetPlugin+":")] = msg
		installers.WarnUnansweredPluginOnce(io.Discard, key, msg)
		return
	}
	if warn != nil {
		warn(key, msg)
		return
	}
	installers.WarnUnansweredPluginOnce(tuiErrWriter, key, msg)
}

// installedWingetApps returns the apps that winget lists. Each app is checked
// on its own, so an identifier winget refuses hides no other app, and at most
// four checks run at once.
func installedWingetApps(ctx context.Context, apps []types.CrossPlatformApp, warn func(key, msg string)) map[string]bool {
	result := make(map[string]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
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
			listed, err := listedByProvider(ctx, opt, wingetPlugin, func(check context.Context, req sdk.Request) (sdk.Response, error) {
				// Only the final error should reach the terminal.
				check = installers.WithPluginStreams(check, func() (sdk.OperationIO, func()) {
					return sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}, nil
				})
				resp, err := runProviderRequest(check, wingetProvider, req)
				mu.Lock()
				reportWingetRestart(ctx, app, resp, warn)
				mu.Unlock()
				return resp, err
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil && ctx.Err() == nil {
				warnWingetCheck(ctx, app.Name, err, warn)
			} else if listed {
				result[app.Name] = true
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

// PreviewPlugins returns plugins with a stand-in for a winget plugin that isn't
// installed yet, which a dry run doesn't install. The scope passed to winget alone decides
// which terminal an install needs, so a preview can still show it.
func PreviewPlugins(plugins map[string]sdk.PluginMetadata) map[string]sdk.PluginMetadata {
	if plugins[wingetPlugin].HasCommand(sdk.CommandInstall) {
		return plugins
	}
	preview := make(map[string]sdk.PluginMetadata, len(plugins)+1)
	maps.Copy(preview, plugins)
	preview[wingetPlugin] = sdk.PluginMetadata{PluginInfo: installers.WingetPreviewInfo()}
	return preview
}

// BinaryPresent reports whether opt's executable is on this host. It also finds
// a mise that winget installed after this terminal started, whose folder is not
// on PATH here yet.
func BinaryPresent(opt types.InstallOption) bool {
	if opt.IsVisualStudio() {
		return false
	}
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
