package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewCurlpipePlugin creates a new Curl Pipe plugin wired for protocol v2.
func NewCurlpipePlugin() *CurlpipePlugin {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	scopePrivs := map[string]*sdk.OperationPrivilege{
		"user": userPriv,
	}
	info := sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-curlpipe",
		Version:      version,
		Description:  "Install scripts and pinned release archives with download verification",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "curl", "download", "script", "installation"},
		Provides:     []string{"curlpipe"},
		Requires:     []string{"curl"},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityDownloadsArtifacts, sdk.CapabilityRequiresInstalledBinary},
		Commands: []sdk.PluginCommand{
			{
				Name:            sdk.CommandEnsureInstalled,
				Description:     "Ensure installation scripts have been executed",
				Usage:           "Execute installation scripts with security validation",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Execute installation scripts from trusted URLs",
				Usage:       "Execute installation scripts with security validation",
				Flags: map[string]string{
					"dry-run": "Show what would be executed without running it",
					"force":   "Skip domain validation (use with caution)",
				},
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove tracked installations (limited support)",
				Usage:       "Remove installations tracked by this plugin",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether each item's installed_binary is present",
				Usage:       "Report per-item installation status",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Reinstall pinned artifacts whose catalog pin changed and re-run unpinned scripts",
				Usage:       "Upgrade items to the catalog's pinned artifact or the vendor's latest release",
				// Upgrade reinstalls what install installed, with the same
				// authority; DevEx ran curlpipe upgrades as install before.
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:        sdk.CommandList,
				Description: "List trusted domains",
				Usage:       "List trusted domains for curl pipe installations",
			},
			{
				Name:        "validate-url",
				Description: "Validate if URL is from a trusted domain",
				Usage:       "Check if a URL is safe for curl pipe installation",
			},
			{
				Name:        "list-trusted",
				Description: "List trusted domains",
				Usage:       "Show list of domains trusted for curl pipe installations",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for curlpipe items and settings",
				Usage:       "Emit item and settings schemas",
			},
			{
				Name:        "preview",
				Description: "Preview installation script",
				Usage:       "Download and preview script before execution",
			},
		},
	}

	plugin := &CurlpipePlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "curl"),
		logger:               sdk.NewDefaultLogger(false),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewCurlpipePlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
