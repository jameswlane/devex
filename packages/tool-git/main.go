package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewGitPlugin creates a new Git plugin wired for protocol v2.
func NewGitPlugin() *GitPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "tool-git",
		Version:     version,
		Description: "Git configuration and alias management for development workflows",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"git", "vcs", "development", "configuration", "aliases"},
		Provides:    []string{"git"},
		Roles:       []string{"vcs"},
		Requires:    []string{},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{
				Name:        "identity",
				Description: "Read or update the global Git identity with undo records",
				Usage:       "identity get | identity set [--name=NAME] [--email=EMAIL]",
				Flags:       map[string]string{"name": "Global user name", "email": "Global user email"},
			},
			{
				Name:        "excludes-file",
				Description: "Read the global Git excludes file path",
				Usage:       "excludes-file",
			},
			{
				Name:        "ssh",
				Description: "Preview SSH key generation or display an existing public key",
				Usage:       "ssh --mode generate|existing --path /absolute/key [--apply]",
				Flags: map[string]string{
					"mode":  "SSH operation mode: generate or existing",
					"path":  "Absolute path to SSH private key",
					"apply": "Consent to generating an unencrypted Ed25519 key",
				},
			},
			{
				Name:        "config",
				Description: "Configure Git settings",
				Usage:       "Set Git user and email; optionally apply missing recommended global settings with --defaults",
				Flags: map[string]string{
					"name":     "Set Git user name",
					"email":    "Set Git user email",
					"defaults": "Apply recommended global settings without overwriting existing values",
				},
			},
			{
				Name:        "aliases",
				Description: "Install Git aliases",
				Usage:       "Install missing recommended Git aliases only with --defaults",
				Flags: map[string]string{
					"defaults": "Install recommended aliases without overwriting existing values",
				},
			},
			{
				Name:        "status",
				Description: "Show Git configuration status",
				Usage:       "Display current Git configuration and version information",
			},
			{
				Name:        "setup",
				Description: "Configure Git via setup protocol",
				Usage:       "Apply Git identity, aliases and pull settings; --defaults also applies missing recommended settings",
				Flags: map[string]string{
					"defaults": "Apply recommended global settings without overwriting existing values",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether Git is installed",
				Usage:       "Report installed or not_installed status for Git",
			},
		},
	}

	plugin := &GitPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewGitPlugin())
}
