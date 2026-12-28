package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// ErrPendingInstalls means all attempted apps succeeded but another terminal is needed.
var ErrPendingInstalls = errors.New("some applications still need another terminal")

type TerminalPlan struct {
	Ready          []types.CrossPlatformApp
	Present        []string
	Other, Blocked []string
	elevated       bool
}

// InstallPrivilege resolves the same operation and flag precedence as the installer.
func InstallPrivilege(opt types.InstallOption, info sdk.PluginInfo) *sdk.OperationPrivilege {
	req := sdk.NewRequest(sdk.CommandInstall)
	if opt.Provider == types.InstallMethodPlugin {
		_, _, parsed, err := installers.BuildPluginCommandRequest(opt.InstallCommand())
		if err != nil {
			return nil
		}
		req = parsed
	} else {
		req.Options.Scope = opt.Scope
		if packages, err := opt.ResolvePackages(); err == nil {
			if _, _, scope := sdk.ParseFlagArgs(packages.Options); scope != "" {
				req.Options.Scope = scope
			}
		}
	}
	return sdk.PluginOperationPrivilege(info, req)
}

// PlanTerminalInstalls uses local metadata only for a preview. Live installs can
// prepare a missing plugin before checking its command privileges.
func PlanTerminalInstalls(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, manager *sdk.ExecutableManager, preview bool) TerminalPlan {
	if runtime.GOOS != "windows" || len(apps) == 0 {
		return TerminalPlan{Ready: apps}
	}
	if !preview {
		manager = installers.InstallManager(ctx, apps)
	}
	if manager == nil {
		return TerminalPlan{Ready: apps}
	}
	plugins := manager.ListPluginsWithContext(ctx)
	return splitTerminalInstalls(apps, sdk.NewPrivilegeResolver().Elevated, plugins, func(app types.CrossPlatformApp) bool {
		if InstallUnfinished(repo, app) {
			return false
		}
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		if opt.Provider == types.InstallMethodPlugin || len(opt.Packages()) == 0 {
			return false
		}
		req, err := installers.PackageInstallRequest(opt.Provider, "", opt.Packages(), opt.Flags())
		if err != nil {
			return false
		}
		req.Command = sdk.CommandIsInstalled
		if req.Options.Scope == "" {
			req.Options.Scope = opt.Scope
		}
		var resp sdk.Response
		err = installers.RunInstalledCheck(ctx, name, len(req.Items), func(check context.Context) error {
			var runErr error
			resp, runErr = manager.Run(sdk.WithUnattended(check), name, req, sdk.PluginRunOptions{})
			return runErr
		})
		return err == nil && confirmedPackages(opt.Packages(), resp.Results)
	})
}

func confirmedPackages(ids []string, results []sdk.Result) bool {
	if len(ids) == 0 || len(results) != len(ids) {
		return false
	}
	present := make(map[string]bool)
	for _, res := range results {
		if res.Status != sdk.StatusInstalled {
			return false
		}
		present[res.Item] = true
	}
	for _, id := range ids {
		if !present[id] {
			return false
		}
	}
	return true
}

func splitTerminalInstalls(apps []types.CrossPlatformApp, elevated bool, plugins map[string]sdk.PluginMetadata, installed func(types.CrossPlatformApp) bool) TerminalPlan {
	plan := TerminalPlan{elevated: elevated}
	pending := make(map[string]bool)
	var candidates []types.CrossPlatformApp
	for _, app := range apps {
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		priv := InstallPrivilege(opt, plugins[name].PluginInfo)
		switch {
		case priv == nil || (priv.Scope == sdk.ScopeSystem) == elevated:
			candidates = append(candidates, app)
		case installed(app):
			plan.Present = append(plan.Present, app.Name)
		default:
			plan.Other = append(plan.Other, app.Name)
			pending[app.Name] = true
		}
	}
	// Selection order is not necessarily topological. Propagate through all
	// dependents before the scheduler sees the reduced set.
	deps := types.InRunDependencies(apps)
	for changed := true; changed; {
		changed = false
		for _, app := range candidates {
			if pending[app.Name] {
				continue
			}
			for _, dep := range deps[app.Name] {
				if pending[dep] {
					pending[app.Name] = true
					changed = true
					break
				}
			}
		}
	}
	for _, app := range candidates {
		if pending[app.Name] {
			plan.Blocked = append(plan.Blocked, app.Name)
		} else {
			plan.Ready = append(plan.Ready, app)
		}
	}
	return plan
}

func (p TerminalPlan) DeferredApps() map[string]bool {
	names := make(map[string]bool)
	for _, name := range p.Other {
		names[name] = true
	}
	for _, name := range p.Blocked {
		names[name] = true
	}
	return names
}

func (p TerminalPlan) Report(out io.Writer, result error) error {
	if len(p.Other) == 0 {
		return result
	}
	other, here := "Run as administrator", "regular terminal"
	if p.elevated {
		other, here = here, other
	}
	fmt.Fprintln(out, "Applications still to install, in order:")
	write := func(terminal string, names []string) {
		fmt.Fprintf(out, "%s: %s\n", terminal, strings.Join(names, ", "))
		fmt.Fprintln(out, terminalCommand(names))
	}
	write(other, p.Other)
	if len(p.Blocked) > 0 {
		write("Then return to "+here, p.Blocked)
	}
	if result != nil {
		return result
	}
	return ErrPendingInstalls
}

func terminalCommand(names []string) string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	args := []string{"devex", "install"}
	if cfg := viper.GetString("config"); cfg != "" {
		if abs, err := filepath.Abs(cfg); err == nil {
			cfg = abs
		}
		args = append(args, "--config", quote(cfg))
	}
	if channel := viper.GetString("channel"); channel != "" {
		args = append(args, "--channel", quote(channel))
	}
	for _, flag := range []string{"offline", "skip-plugin-download", "non-interactive", "no-cache"} {
		if viper.GetBool(flag) {
			args = append(args, "--"+flag)
		}
	}
	args = append(args, "--")
	for _, name := range names {
		args = append(args, quote(name))
	}
	return strings.Join(args, " ")
}
