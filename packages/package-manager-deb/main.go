package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewDebPlugin creates a new DEB plugin wired for protocol v2.
func NewDebPlugin() *DebInstaller {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-deb",
		Version:     version,
		Description: "Debian package (.deb) installer for local and remote packages",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "deb", "debian", "ubuntu", "dpkg"},
		Provides:    []string{"deb"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure .deb packages are installed",
				Usage:       "Install any requested .deb packages with automatic dependency resolution",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install .deb packages from file or URL",
				Usage:       "Install one or more .deb packages with automatic dependency resolution",
				Privilege:   sysPriv,
				Flags: map[string]string{
					"force":         "Force installation even if dependencies are missing",
					"no-deps":       "Skip dependency installation",
					"download-only": "Download packages without installing",
					"target-dir":    "Directory to download packages to",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall installed packages",
				Usage:       "Remove packages installed via dpkg",
				Privilege:   sysPriv,
				Flags: map[string]string{
					"purge": "Remove packages and their configuration files",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if packages are installed",
				Usage:       "Report per-item installed or not_installed status",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade .deb packages from file or URL",
				Usage:       "Upgrade one or more .deb packages",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed dpkg packages",
				Usage:       "List installed packages known to dpkg",
				Privilege:   userPriv,
			},
			{
				Name:        "info",
				Description: "Show information about a .deb package",
				Usage:       "Display detailed information about a .deb file",
				Privilege:   userPriv,
			},
			{
				Name:        "list-files",
				Description: "List files in a .deb package",
				Usage:       "Show all files that will be installed by a .deb package",
				Privilege:   userPriv,
			},
			{
				Name:        "verify",
				Description: "Verify package integrity and dependencies",
				Usage:       "Check if a .deb package can be installed and list missing dependencies",
				Privilege:   userPriv,
			},
			{
				Name:        "extract",
				Description: "Extract .deb package contents without installing",
				Usage:       "Extract package contents to a specified directory",
				Privilege:   userPriv,
				Flags: map[string]string{
					"target-dir": "Directory to extract files to",
				},
			},
		},
	}

	installer := &DebInstaller{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "dpkg"),
		logger:               sdk.NewDefaultLogger(false),
	}
	installer.initProvider(info)
	return installer
}

func main() {
	sdk.Serve(NewDebPlugin())
}
