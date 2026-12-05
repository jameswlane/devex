package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewFlatpakPlugin creates a new Flatpak plugin wired for protocol v2.
func NewFlatpakPlugin() *FlatpakInstaller {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	scopePrivs := map[string]*sdk.OperationPrivilege{
		"user":   userPriv,
		"system": sysPriv,
	}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-flatpak",
		Version:     version,
		Description: "Flatpak universal package manager with system installation support",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "flatpak", "universal", "linux", "sandboxed"},
		Provides:    []string{"flatpak"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:            sdk.CommandEnsureInstalled,
				Description:     "Ensure Flatpak or requested Flatpak applications are installed",
				Usage:           "Install Flatpak if no items are given, or ensure requested apps are installed",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:            sdk.CommandInstall,
				Description:     "Install Flatpak applications",
				Usage:           "Install applications from configured remotes",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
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
				Privilege:   userPriv,
				Flags: map[string]string{
					"unused": "Remove unused runtimes after removal",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if applications are installed",
				Usage:       "Report per-item installed or not_installed status",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed applications and runtimes",
				Usage:       "Upgrade all installed applications and runtimes, or specific apps",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed applications",
				Usage:       "Show installed applications and runtimes",
				Privilege:   userPriv,
				Flags: map[string]string{
					"app":     "List only applications",
					"runtime": "List only runtimes",
				},
			},
			{
				Name:        "update",
				Description: "Update installed applications and runtimes",
				Usage:       "Update all installed applications and runtimes",
				Privilege:   userPriv,
			},
			{
				Name:        "search",
				Description: "Search for applications",
				Usage:       "Search for applications across all configured remotes",
				Privilege:   userPriv,
			},
			{
				Name:            "remote-add",
				Description:     "Add a new remote repository",
				Usage:           "Add remote repository for applications",
				Privilege:       userPriv,
				ScopePrivileges: scopePrivs,
				Flags: map[string]string{
					"if-not-exists": "Don't fail if remote already exists",
					"gpg-import":    "Import GPG key for remote",
				},
			},
			{
				Name:        "remote-remove",
				Description: "Remove a remote repository",
				Usage:       "Remove remote repository",
				Privilege:   userPriv,
			},
			{
				Name:        "remote-list",
				Description: "List configured remotes",
				Usage:       "Show all configured remote repositories",
				Privilege:   userPriv,
			},
			{
				Name:        "info",
				Description: "Show application information",
				Usage:       "Display detailed information about an application",
				Privilege:   userPriv,
			},
			{
				Name:            "add-flathub",
				Description:     "Add Flathub repository",
				Usage:           "Add the main Flathub repository for applications",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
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
