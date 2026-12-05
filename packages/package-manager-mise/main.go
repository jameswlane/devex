package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewMisePlugin creates a new Mise plugin wired for protocol v2.
func NewMisePlugin() *MisePlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-mise",
		Version:     version,
		Description: "Mise development tool version manager with multi-language support",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "mise", "tools", "development", "version-manager"},
		Provides:    []string{"mise"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure Mise or requested tools are installed on the system",
				Usage:       "Install Mise using the official verified script, or ensure requested tools are installed",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install development tools using Mise",
				Usage:       "Install language versions with 'language@version' format (e.g., node@18, python@3.11)",
				Flags: map[string]string{
					"global": "Set as global version (default)",
					"local":  "Set as local version for current directory",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove development tools using Mise",
				Usage:       "Remove language versions from system",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade Mise plugins and tool versions",
				Usage:       "Upgrade Mise plugins and installed tools",
			},
			{
				Name:        "update",
				Description: "Update Mise plugins and tool versions",
				Usage:       "Update Mise plugins and installed tools",
			},
			{
				Name:        "search",
				Description: "Search for available tools",
				Usage:       "Search for available development tools and versions",
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed tools",
				Usage:       "List installed development tools and their versions",
				Flags: map[string]string{
					"all":      "Show all available versions for each tool",
					"current":  "Show only currently active versions",
					"outdated": "Show outdated tools that can be updated",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if tools are installed",
				Usage:       "Reports per-item installed/not_installed status",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for ensure-installed",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for Mise items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	plugin := &MisePlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "mise"),
		logger:               sdk.NewDefaultLogger(false),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewMisePlugin())
}
