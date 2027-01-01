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
		Description: "Shell configuration and management for bash, zsh, fish, and PowerShell",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"shell", "bash", "zsh", "fish", "powershell", "configuration", "dotfiles"},
		Provides:    []string{"shell"},
		Roles:       []string{"shell"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "setup",
				Description: "Set up shell configuration",
				Usage:       "Initialize shell environment with sensible defaults and configurations (bash, zsh, fish, or powershell on Windows)",
				Flags: map[string]string{
					"selected-shell": "Limit setup to the specified shell (bash, zsh, fish, powershell)",
					"shell":          "Target shell (bash, zsh, fish, powershell)",
				},
			},
			{
				Name:        "switch",
				Description: "Switch between shells",
				Usage:       "Change default login shell to bash, zsh, or fish with validation",
				Flags: map[string]string{
					"shell": "Target shell (bash, zsh, fish)",
				},
			},
			{
				Name:        "config",
				Description: "Configure shell settings",
				Usage:       "View and check shell profile configurations for bash, zsh, fish, or powershell",
				Flags:       map[string]string{"shell": "Shell to check (bash, zsh, fish, powershell)"},
			},
			{
				Name:        "backup",
				Description: "Backup shell configurations",
				Usage:       "Create timestamped backup of shell configuration files for bash, zsh, fish, or powershell",
				Flags:       map[string]string{"shell": "Shell to back up (bash, zsh, fish, powershell)"},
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
			{
				Name:        psModulesCommand,
				Description: "Manage CurrentUser PowerShell modules from a trusted repository on Windows",
				Usage:       "powershell-modules <apply|remove> [module...]: reconcile configured PowerShell modules across installed Windows PowerShell editions or uninstall DevEx-managed modules",
				Flags: map[string]string{
					"powershell-repository": "Trusted PowerShellGet repository name (default PSGallery)",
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
