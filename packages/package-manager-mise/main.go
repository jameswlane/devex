package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewMisePlugin creates a new Mise plugin wired for protocol v2.
func NewMisePlugin() *MisePlugin {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-mise",
		Version:      version,
		Description:  "Mise development tool version manager with multi-language support",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "mise", "tools", "development", "version-manager"},
		Provides:     []string{"mise"},
		Roles:        []string{"runtimes"},
		Requires:     []string{"mise"},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandItemFromOperand, Description: "Convert a package operand into a catalog item", Usage: "item-from-operand <package>"},
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure Mise or requested tools are installed on the system",
				Usage:       "Install Mise using the official verified script, or ensure requested tools are installed",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install development tools using Mise",
				Usage:       "Install structured tool specs through mise in a single batched call",
				Flags: map[string]string{
					"global": "Set as global version (default true)",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove development tools using Mise",
				Usage:       "Remove configured tool pins and prune unused installations",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade Mise tool versions",
				Usage:       "Upgrade requested tools or all installed tools",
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
				Usage:       "Reports per-item installed/not_installed status for the requested scope",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for ensure-installed or install",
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

//go:embed metadata.yaml
var metadataYAML []byte
