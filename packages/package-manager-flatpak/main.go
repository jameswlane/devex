package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewFlatpakPlugin creates a new Flatpak plugin wired for protocol v2.
func NewFlatpakPlugin() *FlatpakInstaller {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-flatpak",
		Version:      version,
		Description:  "Flatpak universal package manager with system installation support",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "flatpak", "universal", "linux", "sandboxed"},
		Provides:     []string{"flatpak"},
		Roles:        []string{"desktop-apps"},
		Requires:     []string{},
		Schemas:      []string{},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure Flatpak or requested Flatpak applications are installed",
				Usage:       "Install Flatpak if no items are given, or ensure requested apps are installed",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install Flatpak applications",
				Usage:       "Install applications from configured remotes",
				Flags: map[string]string{
					"user":   "Install for current user only",
					"system": "Install system-wide",
					"remote": "Specify remote to install from",
					"yes":    "Automatically answer yes to prompts",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall Flatpak applications",
				Usage:       "Remove installed applications",
				Flags: map[string]string{
					"user":   "Remove from the current user's installation only",
					"system": "Remove from the system installation only",
					"unused": "Remove unused runtimes after removal",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if applications are installed",
				Usage:       "Report per-item installed or not_installed status",
				Flags: map[string]string{
					"user":   "Check the current user's installation only",
					"system": "Check the system installation only",
				},
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed applications and runtimes",
				Usage:       "Upgrade all installed applications and runtimes, or specific apps",
				Flags: map[string]string{
					"user":   "Upgrade the current user's installation only",
					"system": "Upgrade the system installation only",
				},
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed applications",
				Usage:       "Show installed applications and runtimes",
				Flags: map[string]string{
					"user":    "List the current user's installation only",
					"system":  "List the system installation only",
					"app":     "List only applications",
					"runtime": "List only runtimes",
				},
			},
			{
				Name:        "update",
				Description: "Update installed applications and runtimes",
				Usage:       "Update all installed applications and runtimes",
				Flags: map[string]string{
					"user":   "Update the current user's installation only",
					"system": "Update the system installation only",
				},
			},
			{
				Name:        "search",
				Description: "Search for applications",
				Usage:       "Search for applications across all configured remotes",
				Flags: map[string]string{
					"user":   "Search the current user's remotes only",
					"system": "Search system remotes only",
				},
			},
			{
				Name:        "remote-add",
				Description: "Add a new remote repository",
				Usage:       "Add remote repository for applications",
				Flags: map[string]string{
					"user":          "Add for current user only",
					"system":        "Add system-wide",
					"if-not-exists": "Accepted but not needed: a remote that already exists with the same URL is never an error",
					"gpg-import":    "Verify the remote's signatures with the GPG key in this file",
				},
			},
			{
				Name:        "remote-remove",
				Description: "Remove a remote repository",
				Usage:       "Remove remote repository",
				Flags: map[string]string{
					"user":   "Remove for current user only",
					"system": "Remove system-wide",
				},
			},
			{
				Name:        "remote-list",
				Description: "List configured remotes",
				Usage:       "Show all configured remote repositories",
				Flags: map[string]string{
					"user":   "List the current user's remotes only",
					"system": "List system remotes only",
				},
			},
			{
				Name:        "info",
				Description: "Show application information",
				Usage:       "Display detailed information about an application",
				Flags: map[string]string{
					"user":   "Read the current user's installation only",
					"system": "Read the system installation only",
				},
			},
			{
				Name:        sdk.CommandRepositoryStatus,
				Description: "Check package origin and repository status",
				Flags: map[string]string{
					"user":   "Read the current user's installation only",
					"system": "Read the system installation only",
				},
				Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeUser},
			},
			{
				Name:        "add-flathub",
				Description: "Add Flathub repository",
				Usage:       "Add the main Flathub repository for applications",
				Flags: map[string]string{
					"user":   "Add for current user only",
					"system": "Add system-wide",
				},
			},
		},
	}

	installer := &FlatpakInstaller{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "flatpak"),
		logger:               sdk.NewDefaultLogger(false),
	}
	installer.initProvider(info)
	return installer
}

func main() {
	sdk.Serve(NewFlatpakPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
