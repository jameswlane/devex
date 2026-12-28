package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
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
	// Channels pins the planned channel of each remaining app that offers more
	// than one, or that a configured channel would otherwise apply to, so the
	// printed command installs what this run planned.
	Channels map[string]string
	elevated bool
}

// JoinRecordError adds a failure to record the run to its result. It replaces
// ErrPendingInstalls, which only describes a run where nothing failed.
func JoinRecordError(result, recordErr error) error {
	if recordErr != nil && errors.Is(result, ErrPendingInstalls) {
		return recordErr
	}
	return errors.Join(result, recordErr)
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
		req.Options.Scope = installScope(opt)
	}
	return sdk.PluginOperationPrivilege(info, req)
}

// installScope returns the scope opt installs at: its scope flag, else its
// scope. Without the provider's policy, as offline before the registry was ever
// fetched, the flags can't be checked, so they are read as the catalog has them.
func installScope(opt types.InstallOption) string {
	flags := opt.Flags()
	if packages, err := opt.ResolvePackages(); err == nil {
		flags = packages.Options
	}
	if _, _, scope := sdk.ParseFlagArgs(flags); scope != "" {
		return scope
	}
	return opt.Scope
}

// PlanTerminalInstalls uses local metadata only for a preview. Live installs can
// prepare a missing plugin before checking its command privileges.
func PlanTerminalInstalls(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, manager *sdk.ExecutableManager, preview bool) TerminalPlan {
	if runtime.GOOS != "windows" || len(apps) == 0 {
		return TerminalPlan{Ready: apps}
	}
	if !preview {
		if live := installers.InstallManager(ctx, apps); live != nil {
			manager = live
		}
	}
	if manager == nil {
		return TerminalPlan{Ready: apps}
	}
	plugins := manager.ListPluginsWithContext(ctx)
	if preview {
		plugins = PreviewPlugins(plugins)
	}
	installed := func(app types.CrossPlatformApp) bool {
		// A package can be present while the app still has to switch channels.
		if InstallUnfinished(repo, app) || channels.CheckRefusedChannelSwitch(repo, app) != nil {
			return false
		}
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		if opt.Provider == types.InstallMethodPlugin || len(opt.Packages()) == 0 {
			return false
		}
		req, err := packageQuery(opt)
		if err != nil {
			return false
		}
		var resp sdk.Response
		err = installers.RunInstalledCheck(ctx, name, len(req.Items), func(check context.Context) error {
			var runErr error
			resp, runErr = manager.Run(sdk.WithUnattended(check), name, req, sdk.PluginRunOptions{})
			return runErr
		})
		return err == nil && confirmedPackages(opt.Packages(), resp.Results)
	}
	plan := splitTerminalInstalls(apps, sdk.NewPrivilegeResolver().Elevated, plugins, installed)
	if preview {
		plan.skipPresentWinget(installed)
	}
	if ctx.Err() != nil {
		// Canceled checks answer nothing, so there is no split to report.
		return TerminalPlan{Ready: apps}
	}
	return plan
}

// skipPresentWinget moves the winget apps that are already installed out of a
// preview's plan. A live run asks winget about them just before it installs.
func (p *TerminalPlan) skipPresentWinget(installed func(types.CrossPlatformApp) bool) {
	var ready []types.CrossPlatformApp
	for _, app := range p.Ready {
		if app.SelectedOption().Provider == wingetProvider && installed(app) {
			p.Present = append(p.Present, app.Name)
			continue
		}
		ready = append(ready, app)
	}
	p.Ready = ready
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
	plan.Other = dependencyOrder(plan.Other, deps)
	plan.Blocked = dependencyOrder(plan.Blocked, deps)
	// A configured channel also reaches the printed command, where a dependency
	// this run resolved without it is named like any other app.
	configured := viper.GetString("channel") != ""
	for _, app := range apps {
		if pending[app.Name] && (configured || offersChannels(app)) {
			if plan.Channels == nil {
				plan.Channels = make(map[string]string)
			}
			plan.Channels[app.Name] = app.SelectedChannel()
		}
	}
	return plan
}

func offersChannels(app types.CrossPlatformApp) bool {
	available := 0
	for _, channel := range app.Channels() {
		if channel.Available {
			available++
		}
	}
	return available > 1
}

// dependencyOrder puts each app after the apps it depends on. Otherwise a
// command for one app could install a dependency that a later command pins to
// another channel.
func dependencyOrder(names []string, deps map[string][]string) []string {
	var ordered []string
	visited := make(map[string]bool)
	var visit func(string)
	visit = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		for _, dep := range deps[name] {
			visit(dep)
		}
		if slices.Contains(names, name) {
			ordered = append(ordered, name)
		}
	}
	for _, name := range names {
		visit(name)
	}
	return ordered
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
		for _, command := range terminalCommands(names, p.Channels) {
			fmt.Fprintln(out, command)
		}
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

// powershellQuote returns value as a PowerShell string literal. PowerShell also
// ends a single-quoted string at the typographic quotes U+2018 to U+201B, and
// reads each doubled quote as itself.
func powershellQuote(value string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range value {
		if r == '\'' || (r >= '\u2018' && r <= '\u201b') {
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// terminalCommands returns the install commands for names, in order. --channel
// applies to a whole command, so apps on different channels get their own.
func terminalCommands(names []string, pinned map[string]string) []string {
	base := []string{"devex", "install"}
	if cfg := viper.GetString("config"); cfg != "" {
		if abs, err := filepath.Abs(cfg); err == nil {
			cfg = abs
		}
		base = append(base, "--config", powershellQuote(cfg))
	}
	var flags []string
	for _, flag := range []string{"offline", "skip-plugin-download", "non-interactive", "no-cache"} {
		if viper.GetBool(flag) {
			flags = append(flags, "--"+flag)
		}
	}
	var commands []string
	for start := 0; start < len(names); {
		channel := pinned[names[start]]
		args := slices.Clone(base)
		if channel != "" {
			args = append(args, "--channel", powershellQuote(channel))
		}
		args = append(append(args, flags...), "--")
		for start < len(names) && pinned[names[start]] == channel {
			args = append(args, powershellQuote(names[start]))
			start++
		}
		commands = append(commands, strings.Join(args, " "))
	}
	return commands
}
