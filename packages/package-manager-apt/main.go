package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewAPTPlugin creates a new APT plugin wired for protocol v2.
func NewAPTPlugin() *APTInstaller {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-apt",
		Version:     version,
		Description: "APT package manager support for Debian/Ubuntu systems",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "apt", "debian", "ubuntu", "linux"},
		Provides:    []string{"apt"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages are installed using APT",
				Usage:       "Install any requested packages not already present on the system",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using APT",
				Usage:       "Install one or more packages with automatic dependency resolution",
				Privilege:   sysPriv,
				Flags: map[string]string{
					"yes":        "Automatically answer yes to prompts",
					"update":     "Update package lists before installing",
					"fix-broken": "Attempt to fix broken dependencies",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using APT",
				Usage:       "Remove one or more packages from the system",
				Privilege:   sysPriv,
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
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade all packages when no items are supplied, or only the named packages",
				Privilege:   sysPriv,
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
				Privilege:   sysPriv,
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
				Description: "Add a new APT repository with GPG key",
				Usage:       "Add repository with automatic GPG key handling and validation",
				Privilege:   sysPriv,
				Flags: map[string]string{
					"key-url":         "URL to download the GPG key",
					"key-path":        "Local path to store the GPG key",
					"source-line":     "APT source line to add",
					"source-file":     "File to store the source line",
					"require-dearmor": "Convert ASCII-armored key to binary format",
				},
			},
			{
				Name:        "remove-repository",
				Description: "Remove an APT repository and its GPG key",
				Usage:       "Remove repository source file and associated GPG key",
				Privilege:   sysPriv,
				Flags: map[string]string{
					"source-file": "Source file to remove",
					"key-path":    "GPG key file to remove",
				},
			},
			{
				Name:        "validate-repository",
				Description: "Validate repository configuration and GPG keys",
				Usage:       "Check that repository sources and keys are properly configured",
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
