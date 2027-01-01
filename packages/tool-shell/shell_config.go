package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

// handleConfig displays and checks current shell configuration settings.
func (p *ShellPlugin) handleConfig(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	if err := p.validatePayload(items, settings); err != nil {
		return nil, err
	}

	currentShell, err := resolveShellTarget(cc.Request.Command, items, settings)
	if err != nil {
		return nil, err
	}

	fmt.Println("Shell Configuration Status:")

	if currentShell == "" {
		currentShell = p.DetectCurrentShell()
	}
	if currentShell == "unknown" {
		return nil, fmt.Errorf("could not detect current shell")
	}
	if currentShell == psShellName {
		results, err := p.handlePowerShellConfig(ctx)
		if err != nil {
			return results, err
		}
		return answerItems(items, results, func(about []sdk.Result) sdk.ResultStatus {
			return firstStatus(about, sdk.StatusInstalled, sdk.StatusNotInstalled)
		}), nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}

	fmt.Printf("Current shell: %s\n", currentShell)

	rcFile := p.GetShellConfigFile(currentShell, homeDir)
	if rcFile == "" {
		return nil, fmt.Errorf("unsupported shell: %s", currentShell)
	}

	fmt.Printf("Configuration file: %s\n", rcFile)

	configured, err := p.checkConfigurationStatus(rcFile)
	if err != nil {
		return nil, err
	}

	status := sdk.StatusNotInstalled
	if configured {
		status = sdk.StatusInstalled
	}
	data, _ := json.Marshal(map[string]any{
		"shell":       currentShell,
		"config_file": rcFile,
		"configured":  configured,
	})
	return []sdk.Result{{
		Item:   currentShell,
		Status: status,
		Data:   data,
	}}, nil
}

// checkConfigurationStatus checks and reports the status of shell configuration.
func (p *ShellPlugin) checkConfigurationStatus(rcFile string) (bool, error) {
	if _, err := os.Stat(rcFile); os.IsNotExist(err) {
		fmt.Printf("❌ Configuration file does not exist: %s\n", rcFile)
		fmt.Println("💡 Run 'shell setup' to create it with DevEx configurations")
		return false, nil
	}

	fmt.Printf("✅ Configuration file exists: %s\n", rcFile)

	content, err := os.ReadFile(rcFile)
	if err != nil {
		return false, fmt.Errorf("failed to read configuration file: %w", err)
	}

	if strings.Contains(string(content), managed.Start) || strings.Contains(string(content), "# DevEx Shell Configuration") {
		fmt.Println("✅ DevEx configurations are present")
		p.showDevExConfigurationDetails(string(content))
		return true, nil
	}
	fmt.Println("❌ No DevEx configurations found")
	fmt.Println("💡 Run 'shell setup' to add them")
	return false, nil
}

// showDevExConfigurationDetails shows what DevEx configurations are active.
func (p *ShellPlugin) showDevExConfigurationDetails(content string) {
	fmt.Println("\nDevEx Configuration Features:")

	features := map[string][]string{
		"History Settings": {
			"HISTSIZE", "HISTFILESIZE", "HISTCONTROL", "SAVEHIST",
			"HIST_IGNORE_DUPS", "HIST_IGNORE_SPACE", "SHARE_HISTORY",
		},
		"Color Support": {
			"CLICOLOR", "colors", "fish_color_command", "fish_color_error",
		},
		"Useful Aliases": {
			"alias ll=", "alias la=", "alias l=", "alias ..=", "alias ...=",
		},
	}

	for featureName, keywords := range features {
		hasFeature := false
		for _, keyword := range keywords {
			if strings.Contains(content, keyword) {
				hasFeature = true
				break
			}
		}

		if hasFeature {
			fmt.Printf("  ✅ %s\n", featureName)
		} else {
			fmt.Printf("  ❌ %s\n", featureName)
		}
	}
}
