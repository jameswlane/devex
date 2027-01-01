package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// The tool-shell plugin owns Oh My Zsh: installing it, the bundled Zsh
// defaults and the rc entries. Setup only offers the choice, previews the
// plugin's description on Confirmation, and runs it.
const (
	ohMyZshPlugin  = "tool-shell"
	ohMyZshCommand = "oh-my-zsh"
	// ohMyZshPluginMinVersion is the first release whose oh-my-zsh install runs
	// as the invoking user under sudo.
	ohMyZshPluginMinVersion = "0.3.8"
	defaultOhMyZshTheme     = "robbyrussell"
)

type ohMyZshSelection struct {
	enabled bool
	theme   string
	plugins []string
}

func configuredOhMyZsh(enabled bool) ohMyZshSelection {
	selection := ohMyZshSelection{
		enabled: enabled,
		theme:   defaultOhMyZshTheme,
		plugins: []string{"git"},
	}
	if viper.IsSet("setup.oh_my_zsh.theme") {
		selection.theme = strings.TrimSpace(viper.GetString("setup.oh_my_zsh.theme"))
	}
	if viper.IsSet("setup.oh_my_zsh.plugins") {
		selection.plugins = nil
		if raw, ok := viper.Get("setup.oh_my_zsh.plugins").(string); ok {
			selection.plugins = strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		} else {
			selection.plugins = viper.GetStringSlice("setup.oh_my_zsh.plugins")
		}
	}
	return selection
}

// ohMyZshStep is the plugin step for the Oh My Zsh choice, or nil when it
// does not apply.
func (m *SetupModel) ohMyZshStep() *pluginStep {
	selection := m.selections.ohMyZsh
	if !selection.enabled || m.getSelectedShell() != "zsh" {
		return nil
	}
	return &pluginStep{
		plugin:     ohMyZshPlugin,
		command:    ohMyZshCommand,
		args:       []string{"install", "--theme=" + selection.theme, "--plugins=" + strings.Join(selection.plugins, ",")},
		minVersion: ohMyZshPluginMinVersion,
	}
}

// ohMyZshPreviewFailed reports whether the Oh My Zsh step's preview failed,
// for example because ~/.zshrc points ZSH elsewhere. Setup does not start
// while it has.
func (m *SetupModel) ohMyZshPreviewFailed() bool {
	step := m.ohMyZshStep()
	return step != nil && m.selections.pluginPreviews[step.key()].failed
}

// preflightOhMyZsh describes the Oh My Zsh step again right before
// installing anything, so state that changed since Confirmation stops setup
// before it changes the system.
func (m *SetupModel) preflightOhMyZsh(ctx context.Context) error {
	step := m.ohMyZshStep()
	if step == nil {
		return nil
	}
	preview := m.previewPluginStep(ctx, *step)
	if m.selections.pluginPreviews == nil {
		m.selections.pluginPreviews = map[string]pluginPreview{}
	}
	m.selections.pluginPreviews[step.key()] = preview
	if preview.failed {
		return errors.New(preview.reason)
	}
	if preview.notReady {
		// Without the plugin nothing has checked the choice, and the step
		// would fail only after the applications are installed.
		return fmt.Errorf("the %s plugin is not available to check the Oh My Zsh setup: %s", step.plugin, preview.reason)
	}
	return nil
}

// ohMyZshRefusal returns why a real run would stop at preflightOhMyZsh, from
// the preview of a dry run.
func (m *SetupModel) ohMyZshRefusal() error {
	step := m.ohMyZshStep()
	if step == nil {
		return nil
	}
	if preview := m.selections.pluginPreviews[step.key()]; preview.failed {
		return fmt.Errorf("oh-my-zsh setup: %s", preview.reason)
	}
	return nil
}

// renderOhMyZshPreview lists the Oh My Zsh step's changes on Confirmation.
func (m *SetupModel) renderOhMyZshPreview() string {
	step := m.ohMyZshStep()
	if step == nil {
		return ""
	}
	lines := renderPluginPreview(*step, m.selections.pluginPreviews[step.key()])
	return "  • Oh My Zsh:\n" + strings.Join(lines, "\n") + "\n"
}

// pluginStepResult is what a plugin step reported when it ran.
type pluginStepResult struct {
	changes []string
	undo    []setupundo.Change
}

// runOhMyZshStep runs the Oh My Zsh step; tests replace it.
var runOhMyZshStep = func(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) (pluginStepResult, error) {
	if plugins == nil {
		return pluginStepResult{}, errPluginsNotReady
	}
	if _, err := plugins.EnsurePluginVersionWithContext(ctx, step.plugin, step.minVersion); err != nil {
		return pluginStepResult{}, err
	}
	req, err := sdk.RequestFromArgs(step.command, step.args)
	if err != nil {
		return pluginStepResult{}, err
	}
	return runPluginStep(ctx, plugins, step.plugin, req)
}

func runPluginStep(ctx context.Context, plugins configurationPluginExecutor, plugin string, req sdk.Request) (pluginStepResult, error) {
	var stdout, stderr bytes.Buffer
	resp, runErr := plugins.RunPluginWithOptions(ctx, plugin, req, sdk.PluginRunOptions{
		IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
	})
	// A failed step still reports what it created, so undo can remove it.
	var data json.RawMessage
	for _, res := range resp.Results {
		if len(res.Data) > 0 {
			data = res.Data
			break
		}
	}
	result, decodeErr := decodePluginStepResult(plugin, data)
	if runErr != nil {
		return result, fmt.Errorf("%s %s failed: %w; %s", plugin, req.Command, runErr, strings.TrimSpace(stderr.String()))
	}
	if resErr := resp.Err(); resErr != nil {
		return result, fmt.Errorf("%s %s failed: %w", plugin, req.Command, resErr)
	}
	return result, decodeErr
}

// pluginUndoKinds are the undo records a plugin step may hand to setup.
// `devex undo` checks each one again before it removes anything.
var pluginUndoKinds = map[string]string{
	setupundo.KindCreatedFile: ohMyZshPlugin,
	setupundo.KindOhMyZsh:     ohMyZshPlugin,
	setupundo.KindGitConfig:   gitplugin.Name,
}

// decodePluginStepResult reads a step's `changes` and `undo` result data.
func decodePluginStepResult(plugin string, data json.RawMessage) (pluginStepResult, error) {
	var decoded struct {
		Changes []string           `json:"changes"`
		Undo    []setupundo.Change `json:"undo"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return pluginStepResult{}, fmt.Errorf("read plugin step result: %w", err)
	}
	result := pluginStepResult{changes: decoded.Changes}
	for _, change := range decoded.Undo {
		if pluginUndoKinds[change.Kind] != plugin {
			log.Warn("Ignoring an undo record a plugin step may not create", "kind", change.Kind)
			continue
		}
		result.undo = append(result.undo, change)
	}
	return result, nil
}

// applyOhMyZsh runs the Oh My Zsh step and records what it created for undo.
func (m *SetupModel) applyOhMyZsh(ctx context.Context, plugins *bootstrap.PluginBootstrap) error {
	step := m.ohMyZshStep()
	if step == nil {
		return nil
	}
	result, err := runOhMyZshStep(ctx, plugins, *step)
	m.recordPluginStep(result)
	if err != nil {
		return fmt.Errorf("set up Oh My Zsh: %w", err)
	}
	return nil
}

func (m *SetupModel) recordPluginStep(result pluginStepResult) {
	for _, change := range result.changes {
		m.installation.addChange(displayText(change))
	}
	m.systemUndo.changes = append(m.systemUndo.changes, result.undo...)
}
