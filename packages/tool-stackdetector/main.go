package main

// Build timestamp: 2025-09-06

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// StackDetectorPlugin implements the Stack detection plugin over protocol v2.
type StackDetectorPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[StackDetectorItem, StackDetectorSettings]
}

// NewStackDetectorPlugin creates a new StackDetector plugin wired for protocol v2.
func NewStackDetectorPlugin() *StackDetectorPlugin {
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "tool-stackdetector",
		Version:     version,
		Description: "Development stack detection and analysis for modern development workflows",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"development", "stack", "detection", "analysis", "project"},
		Provides:    []string{"stackdetector"},
		Roles:       []string{"stack-detector"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "detect",
				Description: "Detect development stack",
				Usage:       "Automatically detect technology stack and frameworks in project directory",
				Flags: map[string]string{
					"path": "Directory path to analyze (default: current directory)",
				},
				Privilege: userPriv,
			},
			{
				Name:        "analyze",
				Description: "Analyze project dependencies",
				Usage:       "Deep analysis of project structure, dependencies, and configurations",
				Flags: map[string]string{
					"path":    "Directory path to analyze (default: current directory)",
					"verbose": "Show detailed analysis information",
				},
				Privilege: userPriv,
			},
			{
				Name:        "report",
				Description: "Generate stack report",
				Usage:       "Generate comprehensive report of detected technologies and recommendations",
				Flags: map[string]string{
					"path":   "Directory path to analyze (default: current directory)",
					"format": "Output format (text, json, yaml)",
					"output": "Output file path (default: stdout)",
				},
				Privilege: userPriv,
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned stack detector actions without executing them",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Return JSON schemas for item and settings payloads",
				Privilege:   userPriv,
			},
		},
	}

	plugin := &StackDetectorPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewStackDetectorPlugin())
}
