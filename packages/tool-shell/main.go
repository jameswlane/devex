package main

// Build timestamp: 2025-09-06

import (
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// ShellPlugin implements the Shell configuration plugin
type ShellPlugin struct {
	*sdk.BasePlugin
}

// NewShellPlugin creates a new Shell plugin
func NewShellPlugin() *ShellPlugin {
	info := sdk.PluginInfo{
		Name:        "tool-shell",
		Version:     version,
		Description: "Shell configuration and management for bash, zsh, and fish shells",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"shell", "bash", "zsh", "fish", "configuration", "dotfiles"},
		Commands: []sdk.PluginCommand{
			{
				Name:        "setup",
				Description: "Set up shell configuration",
				Usage:       "Initialize shell environment with sensible defaults and configurations",
			},
			{
				Name:        "switch",
				Description: "Switch between shells",
				Usage:       "Change default shell to bash, zsh, or fish with validation",
				Flags: map[string]string{
					"shell": "Target shell (bash, zsh, fish)",
				},
			},
			{
				Name:        "config",
				Description: "Configure shell settings",
				Usage:       "View and configure shell aliases, functions, and preferences",
			},
			{
				Name:        "backup",
				Description: "Backup shell configurations",
				Usage:       "Create timestamped backup of shell configuration files",
			},
			{
				Name:        "oh-my-zsh",
				Description: "Install Oh My Zsh with the bundled DevEx Zsh defaults",
				Usage:       "oh-my-zsh install [--theme NAME] [--plugins name,name]: clone pinned Oh My Zsh into ~/.oh-my-zsh if absent, deploy the bundled defaults, and load both from the DevEx block in ~/.zshrc. Supports --describe.",
				Flags: map[string]string{
					"theme":   "Oh My Zsh theme (default robbyrussell)",
					"plugins": "Comma-separated Oh My Zsh plugins (default git)",
				},
			},
		},
	}

	return &ShellPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
}

func main() {
	plugin := NewShellPlugin()
	sdk.HandleArgs(plugin, os.Args[1:])
}
