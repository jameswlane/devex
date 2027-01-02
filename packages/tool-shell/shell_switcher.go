package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleSwitch changes the default shell to the specified target shell.
func (p *ShellPlugin) handleSwitch(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return nil, err
	}

	targetShell, err := resolveShellTarget(cc.Request.Command, items, settings)
	if err != nil {
		return nil, err
	}
	if targetShell == "" {
		return nil, fmt.Errorf("shell switch requires a target shell (bash, zsh, fish)")
	}

	if err := p.ValidateShell(targetShell); err != nil {
		return nil, err
	}

	if cc.Options.DryRun {
		fmt.Printf("Would change the login shell to %s with chsh (the system may ask for your account password)\n", targetShell)
		data, _ := json.Marshal(map[string]any{"shell": targetShell, "dry_run": true})
		return []sdk.Result{{
			Item:   targetShell,
			Status: sdk.StatusPlanned,
			Data:   data,
		}}, nil
	}

	fmt.Printf("Switching to %s shell...\n", targetShell)

	shellPath, err := p.getShellPath(ctx, targetShell)
	if err != nil {
		return nil, err
	}

	if err := p.changeDefaultShell(ctx, shellPath); err != nil {
		return nil, err
	}

	fmt.Printf("Successfully switched to %s shell\n", targetShell)
	fmt.Println("Please log out and log back in for the change to take effect")

	data, _ := json.Marshal(map[string]any{"shell": targetShell, "path": shellPath})
	return []sdk.Result{{
		Item:   targetShell,
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{{
			Kind:   "shell",
			Action: "switch",
			Name:   targetShell,
			Detail: map[string]any{"path": shellPath},
		}},
		Data: data,
	}}, nil
}

// ValidateShell validates that the target shell is supported.
func (p *ShellPlugin) ValidateShell(shell string) error {
	validShells := []string{"bash", "zsh", "fish"}
	if shell == psShellName {
		return fmt.Errorf("invalid shell: powershell cannot be set as a login shell on Windows. Valid options are: %s", strings.Join(validShells, ", "))
	}
	for _, validShell := range validShells {
		if shell == validShell {
			return nil
		}
	}
	return fmt.Errorf("invalid shell: %s. Valid options are: %s", shell, strings.Join(validShells, ", "))
}

// getShellPath finds the installation path of the specified shell.
func (p *ShellPlugin) getShellPath(ctx context.Context, shell string) (string, error) {
	shellPath, err := sdk.ExecCommandOutputWithContext(ctx, "which", shell)
	if err != nil {
		return "", fmt.Errorf("shell %s is not installed", shell)
	}
	return strings.TrimSpace(shellPath), nil
}

// changeDefaultShell changes the user's default shell using chsh.
func (p *ShellPlugin) changeDefaultShell(ctx context.Context, shellPath string) error {
	targetUser, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return fmt.Errorf("resolve the user whose shell to change: %w", err)
	}
	fmt.Printf("Changing default login shell for %s to %s with chsh (the system may ask for your password)...\n", targetUser.Username, shellPath)
	if err := sdk.ExecCommandWithContext(ctx, true, "chsh", "-s", shellPath, targetUser.Username); err != nil {
		return fmt.Errorf("failed to change shell: %w", err)
	}
	return nil
}

// describeSwitch previews a login shell change without running chsh.
func (p *ShellPlugin) describeSwitch(ctx context.Context, items []ShellItem, settings ShellSettings) (sdk.Description, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return sdk.Description{}, err
	}
	targetShell, err := resolveShellTarget("switch", items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	if targetShell == "" {
		return sdk.Description{}, fmt.Errorf("shell switch requires a target shell (bash, zsh, fish)")
	}
	if err := p.ValidateShell(targetShell); err != nil {
		return sdk.Description{}, err
	}
	targetUser, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.Description{}, fmt.Errorf("resolve the user whose shell to change: %w", err)
	}
	target := targetShell
	if shellPath, err := p.getShellPath(ctx, targetShell); err == nil && shellPath != "" {
		target = shellPath
	}
	changes := sdk.NewChanges(true)
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionShell,
		Target: target,
		Scope:  sdk.ScopeSystem,
		Detail: fmt.Sprintf("change login shell for %s to %s with chsh", targetUser.Username, target),
	}, nil)
	changes.Note("Changing the login shell runs chsh; the system may ask for your account password (or sudo password when elevated).")
	return changes.Description(p.Info().Name, "switch", nil), nil
}
