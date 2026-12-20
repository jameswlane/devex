package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewAppimagePlugin creates a new AppImage plugin wired for protocol v2.
func NewAppimagePlugin() *AppimagePlugin {
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-appimage",
		Version:      version,
		Description:  "AppImage package manager for Linux with desktop integration",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "appimage", "linux", "portable", "gui"},
		Provides:     []string{"appimage"},
		Roles:        []string{"desktop-apps"},
		Requires:     []string{},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityDownloadsArtifacts},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure AppImage applications are installed",
				Usage:       "Download and install AppImage applications not already present",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install AppImage applications",
				Usage:       "Download and install AppImage with download URL and binary name",
				Flags: map[string]string{
					"gui": "Install to ~/Applications for GUI apps (default)",
					"cli": "Install to ~/.local/bin for CLI tools",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall AppImage applications",
				Usage:       "Remove installed AppImage binaries and desktop entries",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if AppImages are installed",
				Usage:       "Report per-item installed or not_installed status",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade AppImage applications",
				Usage:       "Download and replace installed AppImage binaries",
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed AppImages",
				Usage:       "List AppImages installed in ~/Applications and ~/.local/bin",
			},
			{
				Name:        "validate-url",
				Description: "Validate AppImage download URL",
				Usage:       "Check HTTPS URL accessibility (does not verify AppImage content or integrity)",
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

//go:embed metadata.yaml
var metadataYAML []byte
