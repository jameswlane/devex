package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewAPTPlugin creates a new APT plugin wired for protocol v2.
func NewAPTPlugin() *APTInstaller {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-apt",
		Version:      version,
		Description:  "APT package manager support for Debian/Ubuntu systems",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "apt", "debian", "ubuntu", "linux"},
		Provides:     []string{"apt"},
		Roles:        []string{"system-packages"},
		Requires:     []string{},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages are installed using APT",
				Usage:       "Install any requested packages not already present on the system",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using APT",
				Usage:       "Configure declared sources and debconf preseeds, refresh stale lists once, and install packages",
				Flags: map[string]string{
					"yes":        "Automatically answer yes to prompts",
					"update":     "Force package list refresh before installing",
					"fix-broken": "Attempt to fix broken dependencies",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages and DevEx-owned APT sources",
				Usage:       "Remove packages and clean up DevEx-owned repository sources, pins, and unused keyrings",
				Flags: map[string]string{
					"purge":      "Remove packages and their configuration files",
					"autoremove": "Remove automatically installed dependencies that are no longer needed",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if packages are installed",
				Usage:       "Report per-item installed or not_installed status",
			},
			{
				Name:        sdk.CommandRepositoryStatus,
				Description: "Check package origin and repository status",
				Privilege:   &sdk.OperationPrivilege{Scope: sdk.ScopeUser},
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade all packages when no items are supplied, or only the named packages",
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages or filter by state",
				Flags: map[string]string{
					"installed":  "List only installed packages",
					"upgradable": "List only upgradable packages",
					"manual":     "List manually installed packages",
				},
			},
			{
				Name:        "update",
				Description: "Update package lists",
				Usage:       "Download package information from all configured sources",
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{
				Name:        "info",
				Description: "Show package information",
				Usage:       "Display detailed information about a package",
			},
			{
				Name:        "add-repository",
				Description: "Configure deb822 APT sources, pinned GPG keyrings, and preferences pins",
				Usage:       "Apply item and settings sources with fingerprint-pinned keys and refresh lists once",
			},
			{
				Name:        "remove-repository",
				Description: "Remove DevEx-owned APT sources, pins, and unused keyrings",
				Usage:       "Drop item ownership and delete unchanged DevEx-owned repository files",
			},
			{
				Name:        "validate-repository",
				Description: "Validate repository configuration and GPG keys",
				Usage:       "Validate declared deb822 sources and verify host APT repository configuration",
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for install, uninstall, upgrade, and repository commands",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for APT items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	installer := &APTInstaller{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "apt"),
		logger:               sdk.NewDefaultLogger(false),
	}
	installer.initProvider(info)
	return installer
}

func main() {
	sdk.Serve(NewAPTPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
