package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// useGlobalConfig reports whether tool mutations should target the global mise
// config (--global) rather than the local project config.
func (m *MisePlugin) useGlobalConfig(items []MiseItem, settings MiseSettings) bool {
	if settings.Local {
		return false
	}
	if settings.Global {
		return true
	}
	for _, item := range items {
		if item.Local {
			return false
		}
		if b, ok := item.Options["local"].(bool); ok && b {
			return false
		}
		if item.Global {
			return true
		}
		if b, ok := item.Options["global"].(bool); ok && b {
			return true
		}
	}
	miseLocal := os.Getenv("MISE_LOCAL")
	if miseLocal == "" {
		return true
	}
	if miseLocal != "1" && miseLocal != "true" && miseLocal != "0" && miseLocal != "false" {
		m.logger.Warning("Invalid MISE_LOCAL value, using default --global")
		return true
	}
	return miseLocal != "1" && miseLocal != "true"
}

func collectMiseTools(items []MiseItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no tools specified")
	}
	var tools []string
	for _, item := range items {
		itemTools := item.effectiveTools()
		if len(itemTools) == 0 {
			return nil, fmt.Errorf("no tools specified")
		}
		tools = append(tools, itemTools...)
	}
	return tools, nil
}

// handleInstall installs development tools using Mise.
func (m *MisePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tools, err := collectMiseTools(items)
	if err != nil {
		return nil, err
	}

	for _, tool := range tools {
		if err := m.ValidateToolSpec(tool); err != nil {
			return nil, fmt.Errorf("invalid tool specification '%s': %w", tool, err)
		}
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: miseChanges(item.effectiveTools(), "install"),
			})
		}
		return results, nil
	}

	// `devex install <app>` runs install directly, with no ensure-installed
	// step before it, so install sets mise up itself on a fresh machine.
	if !m.IsAvailable() {
		if err := m.ensureInstalled(ctx, sdk.NewChanges(false)); err != nil {
			return nil, err
		}
		addUserBinToPath()
		if !m.IsAvailable() {
			return nil, fmt.Errorf("mise was installed but is not on PATH; open a new shell and retry")
		}
	}

	m.logger.Printf("Installing tools with Mise: %s\n", strings.Join(tools, ", "))

	if err := m.ensureNodeRuntimeDeps(ctx, tools); err != nil {
		return nil, err
	}

	useArgs := []string{"use"}
	if m.useGlobalConfig(items, settings) {
		useArgs = append(useArgs, "--global")
	}

	hasBackendTool := false
	for _, tool := range tools {
		if strings.Contains(tool, ":") {
			hasBackendTool = true
		}
	}

	if len(tools) > 1 && !hasBackendTool {
		parallelInstaller := NewParallelInstaller(m.logger)

		progressCallback := func(completed, failed, total int) {
			m.logger.Info("Installation progress", "completed", completed, "failed", failed, "total", total)
		}

		installResults, err := parallelInstaller.InstallToolsWithProgress(ctx, tools, progressCallback)
		for _, result := range installResults {
			if result.Success {
				m.logger.Success("Downloaded tool: %s (took %v)", result.Tool, result.Duration)
			} else {
				m.logger.Error("Failed to install tool", result.Error, "tool", result.Tool)
			}
		}
		if err != nil {
			return nil, err
		}

		if err := sdk.ExecCommandWithContext(ctx, false, "mise", append(useArgs, tools...)...); err != nil {
			return nil, fmt.Errorf("failed to activate tools %s: %w", strings.Join(tools, ", "), err)
		}
		m.logger.Success("Installed tools: %s", strings.Join(tools, ", "))
	} else {
		toolDesc := strings.Join(tools, " ")
		if err := sdk.ExecCommandWithContext(ctx, false, "mise", append(useArgs, tools...)...); err != nil {
			return nil, fmt.Errorf("failed to install tool '%s': %w", toolDesc, err)
		}
		m.logger.Success("Installed tool: %s", toolDesc)
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: miseChanges(item.effectiveTools(), "installed"),
		})
	}
	return results, nil
}

// handleUninstall removes development tools using Mise.
func (m *MisePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tools, err := collectMiseTools(items)
	if err != nil {
		return nil, err
	}

	for _, tool := range tools {
		if err := m.ValidateToolSpec(tool); err != nil {
			return nil, fmt.Errorf("invalid tool specification '%s': %w", tool, err)
		}
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: miseChanges(item.effectiveTools(), "remove"),
			})
		}
		return results, nil
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	m.logger.Printf("Removing tools with Mise: %s\n", strings.Join(tools, ", "))

	unuseArgs := []string{"unuse"}
	if m.useGlobalConfig(items, settings) {
		unuseArgs = append(unuseArgs, "--global")
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "mise", append(unuseArgs, tools...)...); err != nil {
		m.logger.Warning("Failed to remove tools %s: %v", strings.Join(tools, ", "), err)
		return nil, err
	}

	pruneArgs := []string{"prune", "--yes"}
	for _, tool := range tools {
		pruneArgs = append(pruneArgs, toolName(tool))
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "mise", pruneArgs...); err != nil {
		return nil, fmt.Errorf("failed to prune removed tools %s: %w", strings.Join(tools, ", "), err)
	}

	m.logger.Success("Removed tools: %s", strings.Join(tools, ", "))
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: miseChanges(item.effectiveTools(), "removed"),
		})
	}
	return results, nil
}

// handleUpdate updates Mise plugins and tool versions.
func (m *MisePlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	return m.handleUpgrade(ctx, cc, items, settings)
}

// handleUpgrade upgrades Mise plugins and tool versions.
func (m *MisePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, _ MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var tools []string
	for _, item := range items {
		for _, tool := range item.effectiveTools() {
			if err := m.ValidateToolSpec(tool); err != nil {
				return nil, fmt.Errorf("invalid tool specification '%s': %w", tool, err)
			}
			tools = append(tools, tool)
		}
	}

	if cc != nil && cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "mise", Status: sdk.StatusPlanned}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: miseChanges(item.effectiveTools(), "upgrade"),
			})
		}
		return results, nil
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	if len(tools) > 0 {
		m.logger.Printf("Updating tools with Mise: %s\n", strings.Join(tools, ", "))
		if err := sdk.ExecCommandWithContext(ctx, false, "mise", append([]string{"upgrade"}, tools...)...); err != nil {
			return nil, fmt.Errorf("failed to update tools %s: %w", strings.Join(tools, ", "), err)
		}

		m.logger.Success("Updated tools: %s", strings.Join(tools, ", "))
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: miseChanges(item.effectiveTools(), "upgraded"),
			})
		}
		return results, nil
	}

	m.logger.Println("Updating Mise plugins and tools...")
	if err := sdk.ExecCommandWithContext(ctx, false, "mise", "plugins", "update"); err != nil {
		m.logger.Warning("Failed to update plugins: %v", err)
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "mise", "upgrade"); err != nil {
		return nil, fmt.Errorf("failed to update tools: %w", err)
	}

	m.logger.Success("Mise plugins and tools updated successfully")
	return []sdk.Result{{Item: "mise", Status: sdk.StatusUpgraded}}, nil
}

// handleSearch searches for available tools.
func (m *MisePlugin) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			terms = append(terms, strings.TrimSpace(item.Query))
			continue
		}
		for _, tool := range item.effectiveTools() {
			if strings.TrimSpace(tool) != "" {
				terms = append(terms, strings.TrimSpace(tool))
			}
		}
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}

	searchTerm := strings.Join(terms, " ")
	if err := m.ValidateCommandArg(searchTerm); err != nil {
		return nil, fmt.Errorf("invalid search term: %w", err)
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	m.logger.Printf("Searching for tools: %s\n", searchTerm)
	if err := sdk.ExecCommandWithContext(ctx, false, "mise", "plugins", "ls-remote", searchTerm); err != nil {
		return nil, fmt.Errorf("failed to search for tools: %w", err)
	}
	return []sdk.Result{{Item: searchTerm, Status: sdk.StatusInstalled}}, nil
}

// handleList lists installed tools.
func (m *MisePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, _ []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	m.logger.Println("Listing installed tools...")
	var err error
	switch {
	case settings.All:
		err = sdk.ExecCommandWithContext(ctx, false, "mise", "ls", "--all")
	case settings.Current:
		err = sdk.ExecCommandWithContext(ctx, false, "mise", "current")
	case settings.Outdated:
		err = sdk.ExecCommandWithContext(ctx, false, "mise", "outdated")
	default:
		err = sdk.ExecCommandWithContext(ctx, false, "mise", "ls")
	}
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "mise", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks whether each requested tool is installed, returning per-item results with exit 0.
func (m *MisePlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []MiseItem, _ MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no tool specified")
	}
	for _, item := range items {
		tools := item.effectiveTools()
		if len(tools) == 0 {
			return nil, fmt.Errorf("no tool specified")
		}
		for _, tool := range tools {
			if err := m.ValidateToolSpec(tool); err != nil {
				return nil, fmt.Errorf("invalid tool specification '%s': %w", tool, err)
			}
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, tool := range item.effectiveTools() {
			installed, err := m.isToolInstalled(ctx, tool)
			if err != nil {
				return results, err
			}
			if !installed {
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}

func (m *MisePlugin) isToolInstalled(ctx context.Context, tool string) (bool, error) {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "mise", "where", tool)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr := string(exitErr.Stderr)
			if strings.Contains(stderr, "not installed") || strings.Contains(stderr, "no versions found") {
				return false, nil
			}
		}
		return false, fmt.Errorf("failed to check whether tool '%s' is installed: %w", tool, err)
	}
	installPath := strings.TrimSpace(output)
	if installPath == "" {
		return false, nil
	}
	m.logger.Success("Tool %s is installed: %s", tool, installPath)
	return true, nil
}

// toolName drops a trailing @version from a tool spec while keeping an npm
// scope: npm:@google/gemini-cli@latest becomes npm:@google/gemini-cli.
func toolName(spec string) string {
	i := strings.LastIndex(spec, "@")
	if i <= 0 || spec[i-1] == ':' {
		return spec
	}
	return spec[:i]
}

func miseChanges(tools []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(tools))
	for _, tool := range tools {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   tool,
		})
	}
	return changes
}
