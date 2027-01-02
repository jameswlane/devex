package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// PreviewInstalledApps returns the apps a real run would skip as already
// installed. It asks only the provider plugins on disk and downloads nothing.
// tracked is the plain run's own check of an app DevEx already tracks; it is
// nil for a run in the TUI, which has no such check. switching names the apps
// whose old channel the run uninstalls first. Docker on Linux is left out: it
// has its own preview.
func PreviewInstalledApps(ctx context.Context, repo types.Repository, apps []types.CrossPlatformApp, switching map[string]bool, tracked func(context.Context, types.CrossPlatformApp) (bool, error)) map[string]bool {
	if len(apps) == 0 {
		return nil
	}
	plugins, err := bootstrap.NewPluginBootstrap(true)
	if err == nil {
		err = plugins.Initialize(ctx)
	}
	if err != nil {
		log.Debug("Installed plugins unavailable for the installed check", "error", err)
	} else {
		defer installers.UsePluginBootstrap(plugins)()
	}
	installed := InstalledApps(ctx, apps)
	markConfigured(repo, apps, installed)
	for name := range switching {
		delete(installed, name)
	}
	result := SkippableInstalledApps(repo, apps, installed)
	for _, app := range apps {
		if installers.IsLinuxDockerOption(app.SelectedOption()) {
			delete(result, app.Name)
		}
	}
	if tracked == nil || repo == nil {
		return result
	}
	// A shared transaction installs its packages again without that check.
	batched := make(map[string]bool)
	if !hasSchedulingBarrier(apps) {
		settled := func(name string) bool { return installed[name] }
		for _, manager := range batchProviders(ctx, apps)[installers.BatchPackages] {
			if group, _ := packageBatchGroup(ctx, manager, apps, settled, nil); len(group) > 1 {
				for _, app := range group {
					batched[app.Name] = true
				}
			}
		}
	}
	for _, app := range apps {
		if installed[app.Name] || switching[app.Name] || batched[app.Name] || LifecycleUnfinished(repo, app.Name) || installers.IsLinuxDockerOption(app.SelectedOption()) {
			continue
		}
		if existing, err := repo.GetApp(app.Name); err != nil || existing == nil {
			continue
		}
		if present, err := tracked(ctx, app); err == nil && present {
			result[app.Name] = true
		}
	}
	return result
}

const (
	aliasAction = "alias"
	unitAction  = "systemd_user"
	// unitRemoveAction takes back what an earlier install did with a unit.
	unitRemoveAction = "systemd_user_remove"
)

// HookStep is one thing an install hook does, with sensitive values redacted.
type HookStep struct {
	// Stage is pre_install or post_install.
	Stage string `json:"stage"`
	// Action is shell, shell_init, alias, path, copy, systemd_user or sleep. The
	// preview also uses it for what the run takes back: shell_remove and
	// systemd_user_remove.
	Action string `json:"action"`
	Scope  string `json:"scope"`
	// Elevate is whether the command needs sudo.
	Elevate bool `json:"elevate,omitempty"`
	// Command is the script of a shell action.
	Command string `json:"command,omitempty"`
	// Line is the shell_init or alias line or PATH directory that goes into File.
	Line string `json:"line,omitempty"`
	File string `json:"file,omitempty"`
	// For text previews, also show the selected shell's exact PATH statement.
	pathEntry string
	// Unchanged means the shell already has Line, so File keeps its content.
	Unchanged   bool   `json:"unchanged,omitempty"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	Seconds     int    `json:"seconds,omitempty"`
	// Unit is the unit of a systemd_user action and Operation what happens to it.
	Unit      string `json:"unit,omitempty"`
	Operation string `json:"operation,omitempty"`
	// Error is why the real run would fail at this step.
	Error string `json:"error,omitempty"`
}

// HookPreview lists what the install hooks of the apps in one run do.
type HookPreview struct {
	added, removed      map[string]bool
	installing, updated []types.CrossPlatformApp
	// units are those that an earlier hook of the run sets up, and deactivated
	// the apps whose units a channel switch stops first.
	units, deactivated map[string]bool
}

// Deactivate records that the run stops and disables app's units before its
// hooks, so those hooks enable and start them again.
func (p *HookPreview) Deactivate(app string) {
	if p.deactivated == nil {
		p.deactivated = make(map[string]bool)
	}
	p.deactivated[normalizeLookup(app)] = true
}

func (p *HookPreview) unitOptions(app string, dry bool) systemduser.Options {
	return systemduser.Options{Dry: dry, Deactivated: dry && p.deactivated[normalizeLookup(app)]}
}

// unitSteps previews the systemd_user action of a hook of app.
func (p *HookPreview) unitSteps(ctx context.Context, app string, hook types.InstallCommand) []HookStep {
	if hook.SystemdUser == nil {
		return nil
	}
	unit := hook.SystemdUser.Unit
	done, err := utils.ApplySystemdUnit(ctx, app, *hook.SystemdUser, p.unitOptions(app, true))
	if err != nil {
		return []HookStep{{Action: unitAction, Unit: unit, Error: err.Error()}}
	}
	if len(done) == 0 || p.units[unit] {
		return []HookStep{{Action: unitAction, Unit: unit, Unchanged: true}}
	}
	if p.units == nil {
		p.units = make(map[string]bool)
	}
	p.units[unit] = true
	return unitHookSteps(unitAction, done)
}

func unitHookSteps(action string, done []systemduser.Step) []HookStep {
	steps := make([]HookStep, len(done))
	for i, step := range done {
		steps[i] = HookStep{Action: action, Unit: step.Unit, Operation: step.Operation, Source: step.Source, File: step.Path, Unchanged: step.Operation == systemduser.OpKeep}
	}
	return steps
}

func (s HookStep) unitStep() systemduser.Step {
	return systemduser.Step{Operation: s.Operation, Unit: printable(s.Unit), Source: printable(s.Source), Path: printable(s.File)}
}

// RemovedKeys returns a copy of the startup lines already removed earlier in
// this preview (for example, by a channel switch).
func (p *HookPreview) RemovedKeys() map[string]bool {
	out := make(map[string]bool, len(p.removed))
	for k, v := range p.removed {
		out[k] = v
	}
	return out
}

// Remove records startup lines that the run takes out before the next app's
// hooks, so those hooks add them again.
func (p *HookPreview) Remove(files []shellrc.Removed) {
	if p.removed == nil {
		p.removed = make(map[string]bool)
	}
	for _, file := range files {
		for _, entry := range file.Entries {
			key := lineKey(file.Path, entry)
			p.removed[key] = true
			delete(p.added, key)
		}
	}
}

func lineKey(file, entry string) string { return file + "\x00" + shellrc.EntryKey(file, entry) }

// Steps returns what app's pre-install and post-install hooks do, in the order
// a real run does it. pluginSettings holds the run's plugin settings, whose
// secrets are redacted too.
func (p *HookPreview) Steps(ctx context.Context, app types.CrossPlatformApp, pluginSettings map[string]map[string]any) (pre, post []HookStep, err error) {
	p.installing = append(p.installing, app)
	opt := app.SelectedOption()
	return p.steps(ctx, app.ToLegacyAppConfig(), struct {
		Option  types.InstallOption
		Plugins map[string]map[string]any
	}{opt, pluginSettings})
}

// TemplateSteps is Steps for an app that a lifecycle template installs.
func (p *HookPreview) TemplateSteps(ctx context.Context, app types.AppConfig, pluginSettings map[string]map[string]any) (pre, post []HookStep, err error) {
	return p.steps(ctx, app, struct {
		App     types.AppConfig
		Plugins map[string]map[string]any
	}{app, pluginSettings})
}

// steps previews the hooks, redacting the sensitive values in source.
func (p *HookPreview) steps(ctx context.Context, app types.AppConfig, source any) (pre, post []HookStep, err error) {
	if len(app.PreInstall)+len(app.PostInstall) == 0 {
		return nil, nil, nil
	}
	redact := state.AuditRedactor(source)
	terminalErr := installers.CheckAppHookTerminal(ctx, app)
	if pre, err = p.stage(ctx, app.Name, "pre_install", app.PreInstall, redact, terminalErr); err != nil {
		return nil, nil, err
	}
	post, err = p.stage(ctx, app.Name, "post_install", app.PostInstall, redact, terminalErr)
	return pre, post, err
}

func (p *HookPreview) stage(ctx context.Context, app, stage string, hooks []types.InstallCommand, redact func(string) string, terminalErr error) ([]HookStep, error) {
	var steps []HookStep
	for _, hook := range hooks {
		privilege, err := utils.InstallHookPrivilege(hook)
		if err != nil {
			return nil, errors.New(redact(err.Error()))
		}
		plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: privilege, Name: "install-hook"})
		if err != nil {
			return nil, err
		}
		add := func(step HookStep) {
			step.Stage, step.Scope = stage, string(privilege.Scope)
			for _, value := range []*string{&step.Command, &step.Line, &step.pathEntry, &step.File, &step.Source, &step.Destination, &step.Error} {
				*value = redact(*value)
			}
			steps = append(steps, step)
		}
		for _, step := range p.shellActions(ctx, hook) {
			add(step)
		}
		if hook.Shell != "" {
			step := HookStep{Action: "shell", Command: hook.Shell, Elevate: plan.Elevate}
			if terminalErr != nil {
				step.Error = terminalErr.Error()
			}
			add(step)
		}
		if hook.Copy != nil {
			add(HookStep{
				Action:      "copy",
				Source:      utils.ExpandUserPlaceholders(hook.Copy.Source, *plan.IntendedUser),
				Destination: utils.ExpandUserPlaceholders(hook.Copy.Destination, *plan.IntendedUser),
			})
		}
		for _, step := range p.unitSteps(ctx, app, hook) {
			add(step)
		}
		if hook.Sleep > 0 {
			add(HookStep{Action: "sleep", Seconds: hook.Sleep})
		}
	}
	return steps, nil
}

func (p *HookPreview) shellActions(ctx context.Context, hook types.InstallCommand) []HookStep {
	if !hook.HasShellActions() {
		return nil
	}
	preview, err := shellrc.PreviewHook(ctx, hook)
	if err != nil {
		step := HookStep{Action: "shell_init", Line: strings.Join(hook.Path, ", "), Error: err.Error()}
		switch {
		case len(hook.ShellInit) > 0:
		case len(hook.Alias) > 0:
			step.Action, step.Line = aliasAction, strings.Join(slices.Sorted(maps.Keys(hook.Alias)), ", ")
		default:
			step.Action = "path"
		}
		return []HookStep{step}
	}
	steps := make([]HookStep, 0, len(preview.Actions))
	for _, action := range preview.Actions {
		step := HookStep{Action: "shell_init", Line: action.Entry, File: action.File, Unchanged: action.Present}
		if action.Dir != "" {
			step.Action, step.Line, step.pathEntry = "path", action.Dir, action.Entry
		}
		if action.Alias != "" {
			step.Action = aliasAction
		}
		// An earlier hook of this run may add the same line.
		if key := lineKey(action.File, action.Entry); !action.Present || p.removed[key] {
			step.Unchanged = p.added[key]
			if p.added == nil {
				p.added = make(map[string]bool)
			}
			p.added[key] = true
			delete(p.removed, key)
		}
		steps = append(steps, step)
	}
	for _, failure := range preview.Failures {
		steps = append(steps, HookStep{Action: "shell_init", Error: failure})
	}
	return steps
}

// Lines returns the step as indented preview lines. A script of several lines
// is shown below its heading.
func (s HookStep) Lines() []string {
	heading := "  Pre-install"
	if s.Stage == "post_install" {
		heading = "  Post-install"
	}
	if s.Error != "" {
		what := strings.TrimSpace(s.Action + " " + printable(s.Line+s.Unit))
		return []string{fmt.Sprintf("%s %s would fail: %s", heading, what, printable(s.Error))}
	}
	switch s.Action {
	case "shell":
		heading += " hook"
		if s.Scope == string(sdk.ScopeSystem) {
			heading += fmt.Sprintf(" (scope=system, elevation required=%t)", s.Elevate)
		}
		script := strings.Split(strings.TrimRight(strings.ReplaceAll(s.Command, "\r\n", "\n"), "\n"), "\n")
		if len(script) == 1 {
			return []string{heading + ": " + printable(script[0])}
		}
		lines := []string{heading + ":"}
		for _, line := range script {
			lines = append(lines, "    | "+printable(line))
		}
		return lines
	case "copy":
		return []string{fmt.Sprintf("%s copy: %s -> %s", heading, printable(s.Source), printable(s.Destination))}
	case "sleep":
		return []string{fmt.Sprintf("%s wait: %ds", heading, s.Seconds)}
	case unitAction:
		if s.Operation == "" {
			return []string{fmt.Sprintf("%s %s: %s is already set up", heading, unitAction, printable(s.Unit))}
		}
		return []string{fmt.Sprintf("%s %s: %s", heading, unitAction, s.unitStep())}
	case unitRemoveAction:
		return []string{s.unitStep().Line(true)}
	case shellRemoveAction:
		return []string{fmt.Sprintf("  Would remove from %s: %s", printable(s.File), printable(s.Line))}
	}
	label := s.Action
	if label == "path" {
		label = "PATH"
	}
	line := fmt.Sprintf("%s %s: add %s to %s", heading, label, printable(s.Line), printable(s.File))
	if s.Unchanged {
		line = fmt.Sprintf("%s %s: %s is already set up in %s", heading, label, printable(s.Line), printable(s.File))
	} else if s.pathEntry != "" {
		return []string{line, "    | " + printable(s.pathEntry)}
	}
	return []string{line}
}

// printable quotes text whose control characters could change the terminal.
func printable(text string) string {
	if strings.ContainsFunc(text, func(r rune) bool { return r != '\t' && !unicode.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}
