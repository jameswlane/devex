package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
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
	// ohMyZshPluginMinVersion is the first tool-shell release with
	// `oh-my-zsh install`.
	ohMyZshPluginMinVersion = "0.2.5"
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
		args:       []string{"install", "--theme", selection.theme, "--plugins", strings.Join(selection.plugins, ",")},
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
	plugin, err := plugins.EnsurePluginVersionWithContext(ctx, step.plugin, step.minVersion)
	if err != nil {
		return pluginStepResult{}, err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, plugin.Path, append([]string{step.command}, step.args...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Ask the plugin to stop rather than killing it, so an interrupted clone
	// can remove itself; kill it only if it does not exit in time.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = pluginStopTimeout
	runErr := cmd.Run()
	output, readErr := readPluginSetupResult(&stdout, step.plugin+" "+step.command)
	// A failed step still reports what it created, so undo can remove it.
	result, decodeErr := decodePluginStepResult(output.Data)
	switch {
	case readErr != nil:
		return result, readErr
	case runErr != nil:
		return result, fmt.Errorf("%s %s failed: %w; %s", step.plugin, step.command, runErr, strings.TrimSpace(stderr.String()))
	case output.Status != string(sdk.SetupStatusSuccess):
		return result, fmt.Errorf("%s %s did not report success; check the plugin installation", step.plugin, step.command)
	}
	return result, decodeErr
}

// pluginStopTimeout is how long a cancelled plugin step may take to clean up.
const pluginStopTimeout = 10 * time.Second

// pluginUndoKinds are the undo records a plugin step may hand to setup.
// `devex undo` checks each one again before it removes anything.
var pluginUndoKinds = map[string]bool{
	setupundo.KindCreatedFile: true,
	setupundo.KindOhMyZsh:     true,
}

// decodePluginStepResult reads a step's `changes` and `undo` result data.
func decodePluginStepResult(data map[string]interface{}) (pluginStepResult, error) {
	var decoded struct {
		Changes []string           `json:"changes"`
		Undo    []setupundo.Change `json:"undo"`
	}
	encoded, err := json.Marshal(data)
	if err == nil {
		err = json.Unmarshal(encoded, &decoded)
	}
	if err != nil {
		return pluginStepResult{}, fmt.Errorf("read plugin step result: %w", err)
	}
	result := pluginStepResult{changes: decoded.Changes}
	for _, change := range decoded.Undo {
		if !pluginUndoKinds[change.Kind] {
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
	for _, change := range result.changes {
		m.installation.addChange(displayText(change))
	}
	m.systemUndo.changes = append(m.systemUndo.changes, result.undo...)
	if err != nil {
		return fmt.Errorf("set up Oh My Zsh: %w", err)
	}
	return nil
}
