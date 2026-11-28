package setup

import (
	"bytes"
	"context"
	"encoding/json"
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
	return ae.executePluginWithSetup(ctx, pluginName, command, configData, state)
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
	if err := joinPlanChannelErrors(plan); err != nil {
		return err
	}
	apps := planApps(plan)
	if len(apps) == 0 {
		return nil
	}
	if shell, ok := state.Answers["selected_shell"].(string); ok {
		ctx = shellrc.WithShell(ctx, shell)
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

	// Prepare parameters
	params := map[string]interface{}{
		"shell": shellName,
	}

	// Execute tool-shell plugin
	return ae.executePluginWithSetup(ctx, "tool-shell", "setup", params, state)
}

// configureGit configures Git with user information
func (ae *ActionExecutor) configureGit(ctx context.Context, gitConfig interface{}, state *types.SetupState) error {
	// Convert git config to parameters
	var params map[string]interface{}

	switch v := gitConfig.(type) {
	case map[string]interface{}:
		params = v
	case string:
		// If it's a string, it might be a variable reference
		if name, ok := state.Answers["git_full_name"].(string); ok {
			if email, ok := state.Answers["git_email"].(string); ok {
				params = map[string]interface{}{
					"name":  name,
					"email": email,
				}
			}
		}
	default:
		return fmt.Errorf("invalid git configuration format")
	}

	if params == nil {
		return fmt.Errorf("failed to resolve git configuration parameters")
	}

	// Execute tool-git plugin
	return ae.executePluginWithSetup(ctx, "tool-git", "setup", params, state)
}

// executePluginWithSetup executes a plugin using the SDK setup protocol
func (ae *ActionExecutor) executePluginWithSetup(
	ctx context.Context,
	pluginName string,
	command string,
	config map[string]interface{},
	state *types.SetupState,
) error {
	if ae.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap is unavailable; initialize plugins before running setup actions")
	}
	pluginInfo, err := ae.pluginBootstrap.EnsurePluginWithContext(ctx, pluginName)
	if err != nil {
		return err
	}

	// Prepare setup input
	input := &sdk.PluginSetupInput{
		Command:    command,
		Config:     config,
		Parameters: state.Answers,
		Environment: sdk.PlatformInfo{
			OS:           ae.platform.OS,
			Distribution: ae.platform.Distribution,
			Desktop:      ae.platform.DesktopEnv,
			Architecture: ae.platform.Architecture,
			HasDesktop:   ae.platform.DesktopEnv != "" && ae.platform.DesktopEnv != "none",
		},
	}

	// Serialize input to JSON
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("failed to marshal plugin input: %w", err)
	}

	// Execute plugin
	cmd := exec.CommandContext(ctx, pluginInfo.Path, command)
	cmd.Stdin = bytes.NewReader(inputJSON)

	// Capture output
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	log.Info("Executing plugin", "plugin", pluginName, "command", command)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("plugin execution failed: %w\nStderr: %s", err, stderr.String())
	}

	// Parse output
	var output sdk.PluginSetupOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		// If JSON parsing fails, treat stdout as plain text
		log.Info("Plugin output", "output", stdout.String())
		return nil
	}

	// Check status
	if output.Status == string(sdk.SetupStatusError) {
		return fmt.Errorf("plugin error: %s", output.Error)
	}

	log.Info("Plugin execution completed", "status", output.Status, "message", output.Message)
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
