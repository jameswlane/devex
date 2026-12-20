package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NPMPlugin implements the npm global package manager over protocol v2.
type NPMPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[NPMItem, NPMSettings]
	logger   sdk.Logger
}

// NewNPMPlugin creates a new npm plugin wired for protocol v2.
func NewNPMPlugin() *NPMPlugin {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-npm",
		Version:      version,
		Description:  "npm package manager for installing global JavaScript packages",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "npm", "javascript", "nodejs", "js-packages", "cross-platform"},
		Provides:     []string{"npm"},
		Roles:        []string{"js-packages"},
		Requires:     []string{"Node.js"},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure global JavaScript packages are installed using npm",
				Usage:       "Install missing global npm packages or verify npm is available",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install global JavaScript packages using npm",
				Usage:       "Install packages globally with npm install -g",
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove global JavaScript packages using npm",
				Usage:       "Remove packages globally with npm uninstall -g",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if global JavaScript packages are installed",
				Usage:       "Reports per-item installed/not_installed status from npm ls -g --json --depth=0",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade global JavaScript packages using npm",
				Usage:       "Upgrade requested packages to latest (or pinned version), or upgrade all global packages",
			},
			{
				Name:        sdk.CommandList,
				Description: "List globally installed JavaScript packages",
				Usage:       "List top-level global npm packages",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for a target command",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for npm items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	plugin := &NPMPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "npm"),
		logger:               sdk.NewDefaultLogger(false),
	}
	plugin.initProvider(info)
	return plugin
}

// SetLogger overrides the plugin logger (used in tests).
func (p *NPMPlugin) SetLogger(logger sdk.Logger) {
	if logger != nil {
		p.logger = logger
	}
}

func main() {
	sdk.Serve(NewNPMPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
