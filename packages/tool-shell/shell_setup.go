package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

// handleSetup initializes shell configuration with sensible defaults over protocol v2.
func (p *ShellPlugin) handleSetup(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return nil, err
	}

	targetShell, err := resolveShellTarget(cc.Request.Command, items, settings)
	if err != nil {
		return nil, err
	}

	cc.Progress("", "Configuring shell...", 10)

	if targetShell == "" {
		targetShell = p.DetectCurrentShell()
		if targetShell == "unknown" {
			return nil, fmt.Errorf("could not detect current shell and no shell specified")
		}
	}

	if targetShell == psShellName {
		results, err := p.handlePowerShellSetup(ctx, cc)
		if err != nil {
			return results, err
		}
		return answerItems(items, results, func(about []sdk.Result) sdk.ResultStatus {
			return firstStatus(about, sdk.StatusAlreadyInstalled, sdk.StatusPlanned, sdk.StatusInstalled)
		}), nil
	}

	cc.Progress(targetShell, fmt.Sprintf("Setting up %s configuration...", targetShell), 30)

	homeDir, err := userHome()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}

	rcFile := p.GetShellConfigFile(targetShell, homeDir)
	if rcFile == "" {
		return nil, fmt.Errorf("unsupported shell: %s", targetShell)
	}

	if cc.Options.DryRun {
		data, _ := json.Marshal(map[string]any{
			"shell":       targetShell,
			"config_file": rcFile,
			"dry_run":     true,
		})
		return []sdk.Result{{
			Item:   targetShell,
			Status: sdk.StatusPlanned,
			Data:   data,
		}}, nil
	}

	cc.Progress(targetShell, "Adding shell configurations...", 70)

	changed, err := p.addShellConfigurations(targetShell, rcFile)
	if err != nil {
		return nil, fmt.Errorf("failed to add configurations: %w", err)
	}

	cc.Progress(targetShell, fmt.Sprintf("Shell %s configured successfully", targetShell), 100)

	data, _ := json.Marshal(map[string]any{
		"shell":       targetShell,
		"config_file": rcFile,
		"configured":  true,
		"changed":     changed,
	})

	status := sdk.StatusInstalled
	var changes []sdk.Change
	if changed {
		changes = []sdk.Change{{
			Kind:   "file",
			Action: "update",
			Name:   rcFile,
			Detail: map[string]any{"shell": targetShell},
		}}
	} else {
		status = sdk.StatusAlreadyInstalled
	}

	return []sdk.Result{{
		Item:    targetShell,
		Status:  status,
		Changes: changes,
		Data:    data,
	}}, nil
}

func resolveShellTarget(command string, items []ShellItem, settings ShellSettings) (string, error) {
	if len(items) > 1 {
		return "", fmt.Errorf("%s takes one shell, as an argument or with --shell", command)
	}
	selected := strings.TrimSpace(settings.SelectedShell)
	configured := strings.TrimSpace(settings.Shell)
	if selected != "" && configured != "" && selected != configured {
		return "", fmt.Errorf("%s got conflicting shells from --shell, --selected-shell, or your config; give only one", command)
	}
	settingShell, settingFlag := configured, "--shell"
	if selected != "" {
		settingShell, settingFlag = selected, "--selected-shell"
	}
	if len(items) == 0 {
		return settingShell, nil
	}
	var itemShell string
	for _, value := range append([]string{items[0].Shell, items[0].ID}, items[0].Packages...) {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if itemShell != "" && itemShell != value {
			return "", fmt.Errorf("%s takes one shell, as an argument or with --shell", command)
		}
		itemShell = value
	}
	if itemShell == "" {
		return "", fmt.Errorf("%s takes one shell, as an argument or with --shell", command)
	}
	if settingShell != "" && settingShell != itemShell {
		return "", fmt.Errorf("%s got a shell as an argument and another from %s or your config; give only one", command, settingFlag)
	}
	return itemShell, nil
}

// GetShellConfigFile returns the configuration file path for the given shell.
func (p *ShellPlugin) GetShellConfigFile(shell, homeDir string) string {
	switch shell {
	case "bash":
		return filepath.Join(homeDir, ".bashrc")
	case "zsh":
		return filepath.Join(homeDir, ".zshrc")
	case "fish":
		return filepath.Join(homeDir, ".config", "fish", "config.fish")
	default:
		return ""
	}
}

// addShellConfigurations adds DevEx configurations to the shell RC file.
func (p *ShellPlugin) addShellConfigurations(shell, rcFile string) (bool, error) {
	configs := p.GetShellConfigs(shell)
	// Retain the descriptive title for existing configuration status consumers.
	entries := append([]string{"# DevEx Shell Configuration"}, configs...)
	changed, err := managed.MergeLegacy(rcFile, entries, configs)
	if err != nil {
		return false, fmt.Errorf("failed to update RC file: %w", err)
	}
	if changed {
		fmt.Printf("Updated %s with DevEx configurations\n", rcFile)
	} else {
		fmt.Println("Shell configuration already up to date")
	}
	return changed, nil
}

// GetShellConfigs returns shell-specific configurations.
func (p *ShellPlugin) GetShellConfigs(shell string) []string {
	switch shell {
	case "bash":
		return []string{
			"# Enable color prompt",
			"export CLICOLOR=1",
			"# Better history settings",
			"export HISTSIZE=10000",
			"export HISTFILESIZE=20000",
			"export HISTCONTROL=ignoreboth:erasedups",
			"# Useful aliases",
			"alias ll='ls -la'",
			"alias la='ls -A'",
			"alias l='ls -CF'",
			"alias ..='cd ..'",
			"alias ...='cd ../..'",
		}
	case "zsh":
		return []string{
			"# Enable colors",
			"autoload -U colors && colors",
			"# Better history settings",
			"HISTSIZE=10000",
			"SAVEHIST=20000",
			"setopt HIST_IGNORE_DUPS",
			"setopt HIST_IGNORE_SPACE",
			"setopt SHARE_HISTORY",
			"# Useful aliases",
			"alias ll='ls -la'",
			"alias la='ls -A'",
			"alias l='ls -CF'",
			"alias ..='cd ..'",
			"alias ...='cd ../..'",
		}
	case "fish":
		return []string{
			"# Fish color settings",
			"set -g fish_color_command green",
			"set -g fish_color_error red",
			"set -g fish_color_param cyan",
			"# Useful aliases",
			"alias ll 'ls -la'",
			"alias la 'ls -A'",
			"alias l 'ls -CF'",
			"alias .. 'cd ..'",
			"alias ... 'cd ../..'",
		}
	case psShellName:
		return powerShellDefaultEntries()
	default:
		return []string{}
	}
}
