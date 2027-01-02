package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ActionExecutor executes actions defined in setup steps
type ActionExecutor struct {
	pluginBootstrap *bootstrap.PluginBootstrap
	settings        config.CrossPlatformSettings
	platform        platform.DetectionResult
	repo            types.Repository
	installApps     func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) error
	out             io.Writer
	// undo collects what the workflow's actions change outside DevEx's
	// configuration.
	undo *SetupModel
}

// NewActionExecutor creates a new action executor
func NewActionExecutor(
	pluginBootstrap *bootstrap.PluginBootstrap,
	settings config.CrossPlatformSettings,
	detectedPlatform platform.DetectionResult,
	repo types.Repository,
) *ActionExecutor {
	return &ActionExecutor{
		pluginBootstrap: pluginBootstrap,
		settings:        settings,
		platform:        detectedPlatform,
		repo:            repo,
		installApps:     tui.StartInstallation,
	}
}

// Execute executes an action with the current state
func (ae *ActionExecutor) Execute(ctx context.Context, action *types.StepAction, state *types.SetupState) error {
	if ae.undo == nil {
		// Any action can change startup files, so record them before the first.
		ae.undo = ae.planningModel(ctx)
		if state != nil && state.Answers["selected_shell"] == shellrc.PowerShell {
			ae.undo.system.shells = []string{shellrc.PowerShell}
		}
		ae.undo.beginSystemUndo(ctx)
	}
	switch action.Type {
	case types.ActionTypeInstall:
		return ae.executeInstall(ctx, action, state)
	case types.ActionTypeConfigure:
		return ae.executeConfigure(ctx, action, state)
	case types.ActionTypePlugin:
		return ae.executePlugin(ctx, action, state)
	case types.ActionTypeExecute:
		return ae.executeCommand(ctx, action, state)
	default:
		return fmt.Errorf("unknown action type: %s", action.Type)
	}
}

// RecordUndo records one undo operation for all actions run so far and returns
// the message that names it, or "" when there is nothing to undo.
func (ae *ActionExecutor) RecordUndo() string {
	if ae.undo == nil {
		return ""
	}
	model := ae.undo
	ae.undo = nil
	model.finishSystemUndo()
	return strings.Join(model.installation.getChanges(), "\n")
}

// executeInstall executes an installation action
func (ae *ActionExecutor) executeInstall(ctx context.Context, action *types.StepAction, state *types.SetupState) error {
	// Extract parameters from action
	params := action.Params
	if params == nil {
		return fmt.Errorf("install action requires params")
	}

	// Get items to install from parameters
	// This could be from user selections or static config
	items, ok := params["install_languages"]
	if ok {
		return ae.installLanguages(ctx, items, state)
	}

	items, ok = params["install_databases"]
	if ok {
		return ae.installDatabases(ctx, items, state)
	}

	items, ok = params["install_desktop_apps"]
	if ok {
		return ae.installDesktopApps(ctx, items, state)
	}

	return fmt.Errorf("install action requires install_languages, install_databases, or install_desktop_apps parameter")
}

// executeConfigure executes a configuration action
func (ae *ActionExecutor) executeConfigure(ctx context.Context, action *types.StepAction, state *types.SetupState) error {
	params := action.Params
	if params == nil {
		return fmt.Errorf("configure action requires params")
	}

	// Handle shell configuration
	if shell, ok := params["configure_shell"]; ok {
		return ae.configureShell(ctx, shell, state)
	}

	// Handle git configuration
	if gitConfig, ok := params["configure_git"]; ok {
		return ae.configureGit(ctx, gitConfig, state)
	}

	return fmt.Errorf("configure action requires configure_shell or configure_git parameter")
}

// executePlugin executes a plugin action directly
func (ae *ActionExecutor) executePlugin(ctx context.Context, action *types.StepAction, state *types.SetupState) error {
	params := action.Params
	if params == nil {
		return fmt.Errorf("plugin action requires params")
	}

	// Get plugin name
	pluginName, ok := params["plugin_name"].(string)
	if !ok {
		return fmt.Errorf("plugin action requires plugin_name parameter")
	}

	// Get command (defaults to "setup")
	command := "setup"
	if cmd, ok := params["command"].(string); ok {
		command = cmd
	}

	// Get config mapping
	var configData map[string]interface{}
	if configMap, ok := params["config_mapping"]; ok {
		configData = ae.resolveConfigMapping(configMap, state)
	}

	// Execute plugin with setup protocol
	return ae.executePluginWithSetup(ctx, pluginName, command, configData)
}

// executeCommand executes a custom shell command
func (ae *ActionExecutor) executeCommand(ctx context.Context, action *types.StepAction, state *types.SetupState) error {
	params := action.Params
	if params == nil {
		return fmt.Errorf("execute action requires params")
	}

	cmdStr, ok := params["command"].(string)
	if !ok {
		return fmt.Errorf("execute action requires command parameter")
	}

	// Execute shell command
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdStr)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// installLanguages installs the selected programming languages from their
// catalog entries, after the prerequisites they list in their dependencies.
func (ae *ActionExecutor) installLanguages(ctx context.Context, items interface{}, state *types.SetupState) error {
	names, err := ae.selectionNames(items, state)
	if err != nil {
		return fmt.Errorf("invalid install_languages format: %w", err)
	}
	model := ae.planningModel(ctx)
	model.system.languages = names
	model.selections.selectedLangs = selectAll(names)
	return ae.installPlanned(ctx, model, state)
}

// installDatabases installs the selected databases from their catalog
// entries, after the prerequisites they list in their dependencies.
func (ae *ActionExecutor) installDatabases(ctx context.Context, items interface{}, state *types.SetupState) error {
	names, err := ae.selectionNames(items, state)
	if err != nil {
		return fmt.Errorf("invalid install_databases format: %w", err)
	}
	model := ae.planningModel(ctx)
	model.system.databases = names
	model.selections.selectedDBs = selectAll(names)
	return ae.installPlanned(ctx, model, state)
}

// planningModel is a setup model with nothing selected, used to plan one
// action's selections the way the default setup plans them.
func (ae *ActionExecutor) planningModel(ctx context.Context) *SetupModel {
	return &SetupModel{
		ctx:      ctx,
		repo:     ae.repo,
		settings: ae.settings,
		system:   SystemInfo{detectedPlatform: ae.platform},
		selections: UISelections{
			skipDefaultApps:  true,
			selectedLangs:    map[int]bool{},
			selectedDBs:      map[int]bool{},
			selectedAIAgents: map[string]bool{},
			selectedChannels: map[string]string{},
		},
	}
}

// installPlanned installs the model's plan: prerequisites first, then the
// selections. The shared installer skips what is already installed.
func (ae *ActionExecutor) installPlanned(ctx context.Context, model *SetupModel, state *types.SetupState) error {
	plan := model.installPlan()
	// A custom flow has no question for it, so it stops before this step changes anything.
	for _, choice := range model.selections.prerequisites {
		if err := choice.need.Refusal(); err != nil {
			return err
		}
	}
	if err := model.selections.conflicts.err; err != nil {
		return err
	}
	for _, note := range model.selections.conflicts.warnings {
		log.Warn(note)
	}
	if err := joinPlanChannelErrors(plan); err != nil {
		return err
	}
	apps := planApps(plan)
	if len(apps) == 0 {
		return nil
	}
	if state != nil {
		if shell, ok := state.Answers["selected_shell"].(string); ok {
			ctx = shellrc.WithShell(ctx, shell)
		}
	}
	return ae.installApps(ctx, apps, ae.repo, ae.settings)
}

func selectAll(names []string) map[int]bool {
	selected := make(map[int]bool, len(names))
	for i := range names {
		selected[i] = true
	}
	return selected
}

// selectionNames returns the names an install action lists, reading a
// "{{.variable}}" reference from the typed answer rather than its string form.
func (ae *ActionExecutor) selectionNames(items interface{}, state *types.SetupState) ([]string, error) {
	if reference, ok := items.(string); ok && strings.HasPrefix(reference, "{{.") && strings.HasSuffix(reference, "}}") {
		variable := strings.TrimSpace(reference[3 : len(reference)-2])
		var exists bool
		items, exists = state.Answers[variable]
		if !exists {
			return nil, fmt.Errorf("selection %q is missing", variable)
		}
	}
	names, err := ae.toStringSlice(items)
	if err != nil {
		return nil, err
	}
	trimmed := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			trimmed = append(trimmed, name)
		}
	}
	return trimmed, nil
}

// installDesktopApps installs desktop applications
func (ae *ActionExecutor) installDesktopApps(ctx context.Context, items interface{}, state *types.SetupState) error {
	names, err := ae.selectionNames(items, state)
	if err != nil {
		return fmt.Errorf("invalid install_desktop_apps format: %w", err)
	}
	catalog := make(map[string]types.CrossPlatformApp)
	for _, app := range ae.settings.GetAllApps() {
		catalog[app.Name] = app
	}
	headlessLinux := (ae.platform.OS == "linux" || (ae.platform.OS == "" && types.CatalogOS() == "linux")) && platform.IsHeadless()
	var apps []types.CrossPlatformApp
	var failures []error
	seen := make(map[string]bool)
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		app, exists := catalog[name]
		if !exists {
			failures = append(failures, fmt.Errorf("desktop app %q: definition not found", name))
			continue
		}
		if headlessLinux && app.RequiresGraphicalDesktop() {
			out := ae.out
			if out == nil {
				out = os.Stdout
			}
			fmt.Fprintln(out, agentapi.HeadlessSkipMessage(app.Name))
			continue
		}
		// Setup keeps an installed app on its recorded channel and refuses
		// to switch it; only `devex install` switches channels.
		resolved, _, err := channels.ResolveForInstall(app, channels.PreferencesFromViper(), channels.InstalledChannelForApp(ae.repo, app))
		if err == nil {
			err = channels.CheckRefusedChannelSwitch(ae.repo, resolved)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("desktop app %q: %w", name, err))
			continue
		}
		apps = append(apps, resolved)
	}
	// Pass exactly the selected definitions as one plan: the shared installer
	// owns skip checks, authorization, lifecycle hooks, lanes and failure aggregation.
	if len(apps) > 0 {
		if need := agentapi.HomebrewNeedOf(apps, ae.repo); !need.Planned {
			// This step plans no prerequisites, so Homebrew can be missing from it where DevEx could install it.
			need.Problem = homebrew.Problem()
			need.Planned = need.Problem == ""
			if err := need.Refusal(); err != nil {
				return errors.Join(append(failures, err)...)
			}
		}
		if shell, ok := state.Answers["selected_shell"].(string); ok {
			ctx = shellrc.WithShell(ctx, shell)
		}
		if err := ae.installApps(ctx, apps, ae.repo, ae.settings); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// configureShell configures the user's shell
func (ae *ActionExecutor) configureShell(ctx context.Context, shell interface{}, state *types.SetupState) error {
	shellName, ok := shell.(string)
	if !ok {
		return fmt.Errorf("invalid shell configuration format")
	}
	shellName, err := resolveShellAnswer(shellName, state)
	if err != nil {
		return err
	}

	if shellName == shellrc.PowerShell {
		if ae.pluginBootstrap == nil {
			return errPluginsNotReady
		}
		return runShellSetup(ctx, ae.pluginBootstrap, shellName)
	}
	params := map[string]interface{}{
		"shell": shellName,
	}

	// Execute tool-shell plugin
	return ae.executePluginWithSetup(ctx, "tool-shell", "setup", params)
}

// resolveShellAnswer reads a "{{.variable}}" reference, as the shipped flow's
// configure_shell: "{{.selected_shell}}" uses, from the setup answers.
func resolveShellAnswer(shell string, state *types.SetupState) (string, error) {
	if !strings.HasPrefix(shell, "{{.") || !strings.HasSuffix(shell, "}}") {
		return shell, nil
	}
	variable := strings.TrimSpace(shell[3 : len(shell)-2])
	var answer string
	if state != nil {
		answer, _ = state.Answers[variable].(string)
	}
	if answer == "" {
		return "", fmt.Errorf("shell answer %q is missing", variable)
	}
	return answer, nil
}

// configureGit uses the same typed plugin requests and undo history as interactive setup.
func (ae *ActionExecutor) configureGit(ctx context.Context, enabled any, state *types.SetupState) error {
	configure, ok := enabled.(bool)
	if !ok {
		return fmt.Errorf("configure_git must be a boolean")
	}
	if !configure {
		return nil
	}
	if ae.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap is unavailable; initialize plugins before running setup actions")
	}
	model := ae.planningModel(ctx)
	model.selections.stack = configuredStack()
	if model.vcsHostName() != "" {
		out := ae.out
		if out == nil {
			out = os.Stdout
		}
		fmt.Fprint(out, model.hostPreview())
		if err := ae.installPlanned(ctx, model, state); err != nil {
			return err
		}
		defer model.printHostResults(out)
	}
	if state != nil {
		model.git.gitFullName, _ = state.Answers["git_full_name"].(string)
		model.git.gitEmail, _ = state.Answers["git_email"].(string)
	}
	model.loadGitIdentity(ctx)
	defer func() {
		ae.undo.systemUndo.changes = append(ae.undo.systemUndo.changes, model.systemUndo.changes...)
	}()
	return model.handleGitConfiguration(ctx, ae.pluginBootstrap)
}

// executePluginWithSetup executes a plugin using the v2 request/response protocol.
func (ae *ActionExecutor) executePluginWithSetup(
	ctx context.Context,
	pluginName string,
	command string,
	config map[string]interface{},
) error {
	if ae.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap is unavailable; initialize plugins before running setup actions")
	}

	// The mapped values are the plugin's own typed settings; unrelated answers stay out.
	var settings any
	if len(config) > 0 {
		settings = config
	}
	settingsRaw, err := sdk.MarshalSettings(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal plugin settings: %w", err)
	}

	req := sdk.Request{
		APIVersion: sdk.APIVersion,
		Command:    command,
		Settings:   settingsRaw,
		Environment: sdk.Environment{
			OS:           ae.platform.OS,
			Distribution: ae.platform.Distribution,
			Version:      ae.platform.Version,
			Arch:         ae.platform.Architecture,
			Desktop:      ae.platform.DesktopEnv,
		},
	}

	var stdout, stderr bytes.Buffer
	log.Info("Executing plugin", "plugin", pluginName, "command", command)

	resp, err := ae.pluginBootstrap.RunPluginWithOptions(ctx, pluginName, req, sdk.PluginRunOptions{
		IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
	})
	if err != nil {
		return fmt.Errorf("plugin execution failed: %w\nStderr: %s", err, stderr.String())
	}

	if resErr := resp.Err(); resErr != nil {
		return fmt.Errorf("plugin error: %w", resErr)
	}

	log.Info("Plugin execution completed", "plugin", pluginName, "command", command, "results", len(resp.Results))
	return nil
}

// resolveConfigMapping resolves config mapping from action params
func (ae *ActionExecutor) resolveConfigMapping(mapping interface{}, state *types.SetupState) map[string]interface{} {
	result := make(map[string]interface{})

	switch v := mapping.(type) {
	case string:
		// Simple variable reference
		if val, ok := state.Answers[v]; ok {
			result[v] = val
		}
	case map[string]interface{}:
		// Complex mapping
		for key, value := range v {
			if strVal, ok := value.(string); ok {
				// Check if it's a variable reference
				if strings.HasPrefix(strVal, "{{") && strings.HasSuffix(strVal, "}}") {
					varName := strings.TrimSpace(strVal[2 : len(strVal)-2])
					if val, ok := state.Answers[varName]; ok {
						result[key] = val
					}
				} else {
					result[key] = value
				}
			} else {
				result[key] = value
			}
		}
	}

	return result
}

// toStringSlice converts various types to []string
func (ae *ActionExecutor) toStringSlice(val interface{}) ([]string, error) {
	switch v := val.(type) {
	case []string:
		return v, nil
	case []interface{}:
		result := make([]string, 0, len(v))
		for _, item := range v {
			if str, ok := item.(string); ok {
				result = append(result, str)
			}
		}
		return result, nil
	case string:
		// Split by comma if it's a single string
		return strings.Split(v, ","), nil
	default:
		return nil, fmt.Errorf("cannot convert %T to []string", val)
	}
}
