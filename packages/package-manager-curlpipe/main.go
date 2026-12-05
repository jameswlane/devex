package main

import (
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
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-curlpipe",
		Version:     version,
		Description: "Direct download and installation via curl with security validation",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "curl", "download", "script", "installation"},
		Provides:    []string{"curlpipe"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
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
					"user":    "Execute the downloaded script as the invoking user without sudo",
				},
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove tracked installations (limited support)",
				Usage:       "Remove installations tracked by this plugin",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check installation status (untracked for curlpipe)",
				Usage:       "Report per-item installation status",
				Privilege:   userPriv,
			},
			{
				Name:            sdk.CommandUpgrade,
				Description:     "Re-run installation scripts to upgrade",
				Usage:           "Re-run vendor installation scripts to fetch the latest release",
				Privilege:       sysPriv,
				ScopePrivileges: scopePrivs,
			},
			{
				Name:        sdk.CommandList,
				Description: "List trusted domains",
				Usage:       "List trusted domains for curl pipe installations",
				Privilege:   userPriv,
			},
			{
				Name:        "validate-url",
				Description: "Validate if URL is from a trusted domain",
				Usage:       "Check if a URL is safe for curl pipe installation",
				Privilege:   userPriv,
			},
			{
				Name:        "list-trusted",
				Description: "List trusted domains",
				Usage:       "Show list of domains trusted for curl pipe installations",
				Privilege:   userPriv,
			},
			{
				Name:        "preview",
				Description: "Preview installation script",
				Usage:       "Download and preview script before execution",
				Privilege:   userPriv,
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
