package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// PipPlugin implements the Pip package manager over protocol v2.
type PipPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[PipItem, PipSettings]
	logger   sdk.Logger
}

// NewPipPlugin creates a new Pip plugin wired for protocol v2.
func NewPipPlugin() *PipPlugin {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	scopePrivs := map[string]*sdk.OperationPrivilege{
		"user":   userPriv,
		"system": sysPriv,
	}

	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-pip",
		Version:     version,
		Description: "Python package installer with virtual environment support",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "pip", "python", "packages", "virtual-environment"},
		Provides:    []string{"pip"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:            sdk.CommandEnsureInstalled,
				Description:     "Ensure Python packages are installed using Pip",
				Usage:           "Install missing Python packages or from requirements.txt",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:            sdk.CommandInstall,
				Description:     "Install Python packages using Pip",
				Usage:           "Install packages with virtual environment detection",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"user":         "Install to user directory",
					"system":       "Force system-wide installation",
					"requirements": "Install from requirements.txt file",
					"upgrade":      "Upgrade packages to latest versions",
				},
			},
			{
				Name:            sdk.CommandUninstall,
				Description:     "Remove Python packages using Pip",
				Usage:           "Remove packages with dependency cleanup",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"yes": "Automatically confirm removal",
				},
			},
			{
				Name:            sdk.CommandUpgrade,
				Description:     "Upgrade installed Python packages",
				Usage:           "Upgrade pip and installed packages to latest versions",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"all": "Update all installed packages",
				},
			},
			{
				Name:            "update",
				Description:     "Update installed packages",
				Usage:           "Update pip and installed packages to latest versions",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"all": "Update all installed packages",
				},
			},
			{
				Name:        "search",
				Description: "Search for Python packages",
				Usage:       "Search PyPI for packages (note: search may be limited)",
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed packages",
				Usage:       "List installed Python packages",
				Flags: map[string]string{
					"outdated": "Show only outdated packages",
					"format":   "Output format (columns, freeze, json)",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if packages are installed",
				Usage:       "Reports per-item installed/not_installed status",
			},
			{
				Name:            "create-venv",
				Description:     "Create a virtual environment",
				Usage:           "Create a Python virtual environment in current directory",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"name": "Virtual environment name (default: venv)",
				},
			},
			{
				Name:        "freeze",
				Description: "Generate requirements.txt",
				Usage:       "Generate requirements.txt from installed packages",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for a target command",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for Pip items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	plugin := &PipPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "pip"),
		logger:               sdk.NewDefaultLogger(false),
	}
	plugin.initProvider(info)
	return plugin
}

// SetLogger overrides the plugin logger (used in tests).
func (p *PipPlugin) SetLogger(logger sdk.Logger) {
	if logger != nil {
		p.logger = logger
	}
}

func main() {
	sdk.Serve(NewPipPlugin())
}
