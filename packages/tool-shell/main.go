package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewShellPlugin creates a new Shell plugin wired for protocol v2.
func NewShellPlugin() *ShellPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "tool-shell",
		Version:     version,
		Description: "Shell configuration and management for bash, zsh, and fish shells",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"shell", "bash", "zsh", "fish", "configuration", "dotfiles"},
		Provides:    []string{"shell"},
		Roles:       []string{"shell"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "setup",
				Description: "Set up shell configuration",
				Usage:       "Initialize shell environment with sensible defaults and configurations",
				Flags: map[string]string{
					"selected-shell": "Limit setup to the specified shell (bash, zsh, fish)",
					"shell":          "Target shell (bash, zsh, fish)",
				},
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
				Usage:       "oh-my-zsh install [--theme NAME] [--plugins name,name]: clone pinned Oh My Zsh into ~/.oh-my-zsh if absent, deploy the bundled defaults, and load both from the DevEx block in ~/.zshrc.",
				Flags: map[string]string{
					"theme":   "Oh My Zsh theme (default robbyrussell)",
					"plugins": "Comma-separated Oh My Zsh plugins (default git)",
				},
			},
		},
	}

	plugin := &ShellPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewShellPlugin())
}
