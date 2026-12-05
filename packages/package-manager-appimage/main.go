package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewAppimagePlugin creates a new AppImage plugin wired for protocol v2.
func NewAppimagePlugin() *AppimagePlugin {
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-appimage",
		Version:     version,
		Description: "AppImage package manager for Linux with desktop integration",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "appimage", "linux", "portable", "gui"},
		Provides:    []string{"appimage"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure AppImage applications are installed",
				Usage:       "Download and install AppImage applications not already present",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install AppImage applications",
				Usage:       "Download and install AppImage with download URL and binary name",
				Privilege:   userPriv,
				Flags: map[string]string{
					"gui": "Install to ~/Applications for GUI apps (default)",
					"cli": "Install to ~/.local/bin for CLI tools",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall AppImage applications",
				Usage:       "Remove installed AppImage binaries and desktop entries",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if AppImages are installed",
				Usage:       "Report per-item installed or not_installed status",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade AppImage applications",
				Usage:       "Download and replace installed AppImage binaries",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed AppImages",
				Usage:       "List AppImages installed in ~/Applications and ~/.local/bin",
				Privilege:   userPriv,
			},
			{
				Name:        "validate-url",
				Description: "Validate AppImage download URL",
				Usage:       "Check HTTPS URL accessibility (does not verify AppImage content or integrity)",
				Privilege:   userPriv,
			},
		},
	}

	plugin := &AppimagePlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "AppImage"),
		logger:               sdk.NewDefaultLogger(false),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewAppimagePlugin())
}
