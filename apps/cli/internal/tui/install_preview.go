package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// PreviewInstalledApps returns the apps a real run would skip as already
// installed. It asks only the provider plugins on disk and downloads nothing.
// tracked is the plain run's own check of an app DevEx already tracks; it is
// nil for a run in the TUI, which has no such check.
func PreviewInstalledApps(ctx context.Context, repo types.Repository, apps []types.CrossPlatformApp, tracked func(context.Context, types.CrossPlatformApp) (bool, error)) map[string]bool {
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
	result := SkippableInstalledApps(repo, apps, installed)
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
		if installed[app.Name] || batched[app.Name] || LifecycleUnfinished(repo, app.Name) {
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

// HookStep is one thing an install hook does, with sensitive values redacted.
type HookStep struct {
	// Stage is pre_install or post_install.
	Stage string `json:"stage"`
	// Action is shell, shell_init, path, copy or sleep.
	Action string `json:"action"`
	Scope  string `json:"scope"`
	// Elevate is whether the command needs sudo.
	Elevate bool `json:"elevate,omitempty"`
	// Command is the script of a shell action.
	Command string `json:"command,omitempty"`
	// Line is the shell_init line or PATH directory that goes into File.
	Line string `json:"line,omitempty"`
	File string `json:"file,omitempty"`
	// Unchanged means the shell already has Line, so File keeps its content.
	Unchanged   bool   `json:"unchanged,omitempty"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	Seconds     int    `json:"seconds,omitempty"`
	// Error is why the real run would fail at this step.
	Error string `json:"error,omitempty"`
}

// HookPreview lists what the install hooks of the apps in one run do.
type HookPreview struct {
	added map[string]bool
}

// Steps returns what app's pre-install and post-install hooks do, in the order
// a real run does it. pluginSettings holds the run's plugin settings, whose
// secrets are redacted too.
func (p *HookPreview) Steps(ctx context.Context, app types.CrossPlatformApp, pluginSettings map[string]map[string]any) (pre, post []HookStep, err error) {
	opt := app.SelectedOption()
	return p.steps(ctx, opt.Hooks.PreInstall, opt.Hooks.PostInstall, struct {
		Option  types.InstallOption
		Plugins map[string]map[string]any
	}{opt, pluginSettings})
}

// TemplateSteps is Steps for an app that a lifecycle template installs.
func (p *HookPreview) TemplateSteps(ctx context.Context, app types.AppConfig) (pre, post []HookStep, err error) {
	return p.steps(ctx, app.PreInstall, app.PostInstall, app)
}

// steps previews the hooks, redacting the sensitive values in source.
func (p *HookPreview) steps(ctx context.Context, preInstall, postInstall []types.InstallCommand, source any) (pre, post []HookStep, err error) {
	if len(preInstall)+len(postInstall) == 0 {
		return nil, nil, nil
	}
	redact := state.AuditRedactor(source)
	if pre, err = p.stage(ctx, "pre_install", preInstall, redact); err != nil {
		return nil, nil, err
	}
	post, err = p.stage(ctx, "post_install", postInstall, redact)
	return pre, post, err
}

func (p *HookPreview) stage(ctx context.Context, stage string, hooks []types.InstallCommand, redact func(string) string) ([]HookStep, error) {
	var steps []HookStep
	for _, hook := range hooks {
		privilege, err := utils.InstallHookPrivilege(hook)
		if err != nil {
			return nil, err
		}
		plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: privilege, Name: "install-hook"})
		if err != nil {
			return nil, err
		}
		add := func(step HookStep) {
			step.Stage, step.Scope = stage, string(privilege.Scope)
			for _, value := range []*string{&step.Command, &step.Line, &step.Source, &step.Destination, &step.Error} {
				*value = redact(*value)
			}
			steps = append(steps, step)
		}
		for _, step := range p.shellActions(ctx, hook) {
			add(step)
		}
		if hook.Shell != "" {
			add(HookStep{Action: "shell", Command: hook.Shell, Elevate: plan.Elevate})
		}
		if hook.Copy != nil {
			add(HookStep{
				Action:      "copy",
				Source:      utils.ExpandUserPlaceholders(hook.Copy.Source, *plan.IntendedUser),
				Destination: utils.ExpandUserPlaceholders(hook.Copy.Destination, *plan.IntendedUser),
			})
		}
		if hook.Sleep > 0 {
			add(HookStep{Action: "sleep", Seconds: hook.Sleep})
		}
	}
	return steps, nil
}

func (p *HookPreview) shellActions(ctx context.Context, hook types.InstallCommand) []HookStep {
	if len(hook.ShellInit) == 0 && len(hook.Path) == 0 {
		return nil
	}
	preview, err := shellrc.PreviewActions(ctx, hook.ShellInit, hook.Path)
	if err != nil {
		action := "shell_init"
		if len(hook.ShellInit) == 0 {
			action = "path"
		}
		return []HookStep{{Action: action, Line: strings.Join(hook.Path, ", "), Error: err.Error()}}
	}
	steps := make([]HookStep, 0, len(preview.Actions))
	for _, action := range preview.Actions {
		step := HookStep{Action: "shell_init", Line: action.Entry, File: preview.File, Unchanged: action.Present}
		if action.Dir != "" {
			step.Action, step.Line = "path", action.Dir
		}
		// An earlier hook of this run may add the same line.
		if key := preview.File + "\x00" + strings.TrimSpace(action.Entry); !action.Present {
			step.Unchanged = p.added[key]
			if p.added == nil {
				p.added = make(map[string]bool)
			}
			p.added[key] = true
		}
		steps = append(steps, step)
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
		what := strings.TrimSpace(s.Action + " " + printable(s.Line))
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
	}
	label := s.Action
	if label == "path" {
		label = "PATH"
	}
	line := fmt.Sprintf("%s %s: add %s to %s", heading, label, printable(s.Line), printable(s.File))
	if s.Unchanged {
		line = fmt.Sprintf("%s %s: %s is already set up", heading, label, printable(s.Line))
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
