package main

import (
	_ "embed"
	"fmt"
	"os"
	"sync"

	"github.com/Masterminds/semver/v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// PNPMPlugin implements the pnpm global package manager over protocol v2.
type PNPMPlugin struct {
	*sdk.PackageManagerPlugin
	provider       *sdk.Provider[PNPMItem, PNPMSettings]
	logger         sdk.Logger
	versionMu      sync.Mutex
	versionChecked bool
	pnpmVersion    *semver.Version
	viewMu         sync.Mutex
	viewEnv        []string
	viewEnvErr     error
}

// NewPNPMPlugin creates a new pnpm plugin wired for protocol v2.
func NewPNPMPlugin() *PNPMPlugin {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-pnpm",
		Version:      version,
		Description:  "pnpm package manager for installing global JavaScript packages",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "pnpm", "javascript", "nodejs", "js-packages", "cross-platform"},
		Provides:     []string{"pnpm"},
		Roles:        []string{"js-packages"},
		Requires:     []string{"pnpm", "Node.js"},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure global JavaScript packages are installed using pnpm",
				Usage:       "Install missing global pnpm packages or verify pnpm is available",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install global JavaScript packages using pnpm",
				Usage:       "Install packages globally with pnpm add -g",
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove global JavaScript packages using pnpm",
				Usage:       "Remove packages globally with pnpm remove -g",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if global JavaScript packages are installed",
				Usage:       "Reports per-item installed/not_installed status from pnpm ls -g --json",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade global JavaScript packages using pnpm",
				Usage:       "Upgrade requested packages to latest (or pinned version), or upgrade all global packages",
			},
			{
				Name:        sdk.CommandList,
				Description: "List globally installed JavaScript packages",
				Usage:       "List top-level global pnpm packages",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for a target command",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for pnpm items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	plugin := &PNPMPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "pnpm"),
		logger:               warningLogger{sdk.NewDefaultLogger(false)},
	}
	plugin.initProvider(info)
	return plugin
}

// The SDK default logger writes warnings to stdout. Keep diagnostics on stderr.
type warningLogger struct{ sdk.Logger }

func (warningLogger) Warning(msg string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "Warning: "+msg+"\n", args...)
}

// SetLogger overrides the plugin logger (used in tests).
func (p *PNPMPlugin) SetLogger(logger sdk.Logger) {
	if logger != nil {
		p.logger = logger
	}
}

func main() {
	sdk.Serve(NewPNPMPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
