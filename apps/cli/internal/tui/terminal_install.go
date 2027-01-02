package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// ErrPendingInstalls means all attempted apps succeeded but some still need attention.
var ErrPendingInstalls = errors.New("some applications still need to be installed")

type TerminalPlan struct {
	Administrator   []string
	Ready           []types.CrossPlatformApp
	Present         []string
	Other, Blocked  []string
	Waiting         []string
	WaitReason      string
	desktopReport   func(io.Writer, error) bool
	desktopOutcomes *OutcomeRecorder
	Refused         []AppResult
	hookDeferrals   map[string]error
	preview         bool
	rollback        bool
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
	return installers.PackagePrivilege(info, opt.Provider, opt.InstallCommand(), installScope(opt))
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
	plan := planWindowsInstalls(ctx, apps, repo, manager, preview, true)
	plan.preview = preview
	plan.TrackDocker(ctx, apps)
	plan.holdContainers(ctx, repo)
	return plan
}

// AdministratorRightsError names the app that needs administrator rights, so a
// batch error can be matched to that app alone.
type AdministratorRightsError string

func (name AdministratorRightsError) Error() string {
	return fmt.Sprintf("%s: %v", string(name), installers.ErrAdministratorRights)
}

func (AdministratorRightsError) Unwrap() error { return installers.ErrAdministratorRights }

// CheckRollbackTerminals requires the whole batch to be runnable here. A
// rollback run reinstalls even present packages, except for Docker.
func CheckRollbackTerminals(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, manager *sdk.ExecutableManager, preview bool) error {
	plan := planWindowsInstalls(ctx, apps, repo, manager, preview, false)
	issues := make([]error, 0, len(plan.Refused)+len(plan.Other)+len(plan.Blocked))
	for _, failure := range plan.Refused {
		issues = append(issues, fmt.Errorf("%s: %w", failure.Name, failure.Err))
	}
	for _, name := range plan.Other {
		reason := "Run as administrator is required"
		if plan.elevated {
			reason = "a regular terminal is required"
		}
		if err := plan.hookDeferrals[name]; err != nil {
			reason = err.Error()
		}
		if slices.Contains(plan.Administrator, name) {
			issues = append(issues, AdministratorRightsError(name))
		} else {
			issues = append(issues, fmt.Errorf("%s: %s", name, reason))
		}
	}
	for _, name := range plan.Blocked {
		issues = append(issues, fmt.Errorf("%s: blocked by a dependency that needs another terminal", name))
	}
	if err := errors.Join(issues...); err != nil {
		return fmt.Errorf("cannot install the rollback batch in this terminal: %w", err)
	}
	if err := CheckRollbackDocker(ctx, apps, preview); err != nil {
		return err
	}
	return ctx.Err()
}

func planWindowsInstalls(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, manager *sdk.ExecutableManager, preview, skipPresent bool) TerminalPlan {
	if runtime.GOOS != "windows" || types.CatalogOS() != "windows" || len(apps) == 0 {
		return TerminalPlan{Ready: apps}
	}
	if !preview {
		if live := installers.InstallManager(ctx, apps); live != nil {
			manager = live
		}
	}
	var plugins map[string]sdk.PluginMetadata
	if manager != nil {
		plugins = manager.ListPluginsWithContext(ctx)
	}
	plugins = PreviewPlugins(plugins)
	installed := func(app types.CrossPlatformApp) bool {
		// A package can be present while the app still has to switch channels.
		if !skipPresent || InstallUnfinished(repo, app) || channels.CheckRefusedChannelSwitch(repo, app) != nil {
			return false
		}
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		if BinaryPresent(opt) || Configured(repo, app) {
			return true
		}
		if manager == nil || opt.Provider == types.InstallMethodPlugin || len(opt.Packages()) == 0 {
			return false
		}
		listed, err := listedByProvider(ctx, opt, name, func(check context.Context, req sdk.Request) (sdk.Response, error) {
			if opt.IsVisualStudio() {
				if err := installers.CheckTerminalVisualStudio(check, manager, req, preview); err != nil {
					return sdk.Response{}, err
				}
			}
			resp, err := manager.Run(sdk.WithUnattended(check), name, req, sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}})
			if name == wingetPlugin {
				reportWingetRestart(ctx, app, resp, nil)
			}
			return resp, err
		})
		if err != nil && ctx.Err() == nil && name == wingetPlugin {
			warnWingetCheck(ctx, app.Name, err, nil)
		}
		return err == nil && listed
	}
	plan := splitTerminalInstalls(apps, sdk.NewPrivilegeResolver().Elevated, plugins, installed)
	plan.preview = preview
	if ctx.Err() != nil {
		// Canceled checks answer nothing, so there is no split to report.
		return TerminalPlan{Ready: apps}
	}
	return plan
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
	plan := TerminalPlan{elevated: elevated, hookDeferrals: make(map[string]error)}
	admin := make(map[string]bool)
	pending := make(map[string]bool)
	refused := make(map[string]error)
	candidates := make(map[string]*types.CrossPlatformApp)
	names := make([]string, 0, len(apps))
	for i := range apps {
		app := apps[i]
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		var scope sdk.OperationScope
		if priv := InstallPrivilege(opt, plugins[name].PluginInfo); priv != nil && !opt.IsHookDrivenCurlpipe() {
			scope = priv.Scope
		} else if opt.Provider == types.InstallMethodVendor && installScope(opt) != string(sdk.ScopeSystem) {
			// An installer for one account would use the administrator's account.
			// For all users, either terminal works: the plugin lets Windows ask.
			scope = sdk.ScopeUser
		}
		hook, err := utils.WindowsHookScope(opt.Hooks, scope)
		if hook != "" {
			scope = hook
		}
		switch {
		case err == nil && (scope == "" || (scope == sdk.ScopeSystem) == elevated):
			candidates[app.Name] = &apps[i]
		case installed(app):
			// Already satisfied apps need no elevation.
			plan.Present = append(plan.Present, app.Name)
			continue
		case err != nil:
			refused[app.Name] = err
		default:
			pending[app.Name] = true
			if !elevated && opt.IsVisualStudio() && hook == "" {
				admin[app.Name] = true
			}
			if hook != "" {
				plan.hookDeferrals[app.Name] = utils.WindowsHookTerminal(hook, elevated)
			}
		}
		names = append(names, app.Name)
	}
	// An impossible hook takes precedence over deferral, even for a dependent that
	// would otherwise be listed for the other terminal.
	deps := types.InRunDependencies(apps)
	for _, name := range dependencyOrder(names, deps) {
		other := pending[name]
		for _, dep := range deps[name] {
			if refused[dep] != nil && refused[name] == nil {
				refused[name] = fmt.Errorf("dependency %s cannot be installed", dep)
			}
			if pending[dep] {
				pending[name] = true
			}
		}
		// Only a dependency can keep a candidate out of this terminal. Check
		// it before propagating the dependency's failure or deferral.
		if app := candidates[name]; app != nil && (refused[name] != nil || pending[name]) && installed(*app) {
			plan.Present = append(plan.Present, name)
			delete(refused, name)
			delete(pending, name)
			delete(candidates, name)
			continue
		}
		switch {
		case refused[name] != nil:
			plan.Refused = append(plan.Refused, AppResult{Name: name, Outcome: OutcomeFailed, Err: refused[name]})
			delete(pending, name)
		case other:
			if admin[name] {
				plan.Administrator = append(plan.Administrator, name)
			}
			plan.Other = append(plan.Other, name)
		case pending[name]:
			plan.Blocked = append(plan.Blocked, name)
		}
	}
	for _, app := range apps {
		if candidates[app.Name] != nil && refused[app.Name] == nil && !pending[app.Name] {
			plan.Ready = append(plan.Ready, app)
		}
	}
	plan.pinDeferredChannels(apps, pending)
	return plan
}

func (p *TerminalPlan) pinDeferredChannels(apps []types.CrossPlatformApp, pending map[string]bool) {
	// A configured channel also reaches the printed command, where a dependency
	// this run resolved without it is named like any other app.
	configured := viper.GetString("channel") != ""
	for _, app := range apps {
		if pending[app.Name] && (configured || offersChannels(app)) {
			if p.Channels == nil {
				p.Channels = make(map[string]string)
			}
			p.Channels[app.Name] = app.SelectedChannel()
		}
	}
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

// DeferredPrivilege includes the scope of a shell hook even when there is
// no package operation or the provider declares no install privilege.
func (p TerminalPlan) DeferredPrivilege(name string, pkg *sdk.OperationPrivilege) *sdk.OperationPrivilege {
	if p.hookDeferrals[name] == nil {
		return pkg
	}
	if p.elevated {
		return &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	}
	return &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
}

func (p TerminalPlan) DeferredApps() map[string]bool {
	names := make(map[string]bool)
	for _, name := range p.Other {
		names[name] = true
	}
	for _, name := range p.Waiting {
		names[name] = true
	}
	for _, name := range p.Blocked {
		names[name] = true
	}
	return names
}

func (p TerminalPlan) Report(out io.Writer, result error) error {
	return p.report(out, result, true)
}

func (p TerminalPlan) report(out io.Writer, result error, printRefusals bool) error {
	if out == nil {
		out = io.Discard
	}
	for _, failure := range p.Refused {
		if p.preview {
			fmt.Fprintf(out, "%s would fail: %v\n", failure.Name, failure.Err)
		} else {
			err := fmt.Errorf("failed %s: %w", failure.Name, failure.Err)
			if printRefusals {
				fmt.Fprintln(out, err)
			}
			result = errors.Join(result, err)
		}
	}
	if p.desktopReport != nil && !p.desktopReport(out, result) {
		p.RefuseDesktop()
	}
	if len(p.Other) > 0 {
		if !p.preview {
			for _, name := range p.Administrator {
				fmt.Fprintln(out, OutcomeAdministratorRequired.FailureMessage(name, errors.New("open a terminal with Run as administrator")))
			}
		}
		p.reportTerminals(out)
	}
	if len(p.Waiting) > 0 {
		fmt.Fprintf(out, "Waiting for Docker: %s. %s\n", strings.Join(p.Waiting, ", "), p.WaitReason)
		for _, command := range terminalCommands(p.Waiting, p.Channels) {
			fmt.Fprintln(out, command)
		}
	}
	if result == nil && (len(p.Other) > 0 || len(p.Waiting) > 0) {
		return ErrPendingInstalls
	}
	return result
}

func (p TerminalPlan) reportTerminals(out io.Writer) {
	// These apps can still install, only not from this terminal.
	for _, name := range p.Other {
		if err := p.hookDeferrals[name]; err != nil {
			fmt.Fprintf(out, "%s needs another terminal: %v\n", name, err)
		}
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
}

// PowerShellQuote returns value as a PowerShell string literal. PowerShell also
// ends a single-quoted string at the typographic quotes U+2018 to U+201B, and
// reads each doubled quote as itself.
func PowerShellQuote(value string) string {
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
	quote := PowerShellQuote
	if types.CatalogOS() == "darwin" {
		quote = InstallArg
	}
	base := []string{"devex", "install"}
	if cfg := viper.GetString("config"); cfg != "" {
		if abs, err := filepath.Abs(cfg); err == nil {
			cfg = abs
		}
		base = append(base, "--config", quote(cfg))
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
			args = append(args, "--channel", quote(channel))
		}
		args = append(append(args, flags...), "--")
		for start < len(names) && pinned[names[start]] == channel {
			args = append(args, quote(names[start]))
			start++
		}
		commands = append(commands, strings.Join(args, " "))
	}
	return commands
}

var simpleInstallArg = regexp.MustCompile(`^[a-zA-Z0-9_./+:@-]+$`)

// InstallArg quotes one application or channel argument for the user's shell.
func InstallArg(value string) string {
	endOfParameters := value == "--" && types.CatalogOS() == "windows"
	if !endOfParameters && simpleInstallArg.MatchString(value) && !strings.HasPrefix(value, "@") {
		return value
	}
	if types.CatalogOS() == "windows" {
		return PowerShellQuote(value)
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
