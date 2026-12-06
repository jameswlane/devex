package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// StackDetectorItem is a typed per-item payload accepted by tool-stackdetector commands.
type StackDetectorItem struct {
	sdk.PackagesItem
	Path   string `json:"path,omitempty"`
	Format string `json:"format,omitempty"`
	Output string `json:"output,omitempty"`
}

// StackDetectorSettings holds provider-wide settings for tool-stackdetector commands.
type StackDetectorSettings struct {
	Path    string `json:"path,omitempty"`
	Verbose bool   `json:"verbose,omitempty"`
	Format  string `json:"format,omitempty"`
	Output  string `json:"output,omitempty"`
}

func (p *StackDetectorPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[StackDetectorItem, StackDetectorSettings](info)
	prov.Handle("detect", p.handleDetect)
	prov.Handle("analyze", p.handleAnalyze)
	prov.Handle("report", p.handleReport)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *StackDetectorPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *StackDetectorPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

type stackTarget struct {
	dir    string
	format string
	output string
}

func resolveTargets(items []StackDetectorItem, settings StackDetectorSettings) []stackTarget {
	defaultDir := strings.TrimSpace(settings.Path)
	if defaultDir == "" {
		defaultDir = "."
	}
	defaultFormat := strings.TrimSpace(settings.Format)
	if defaultFormat == "" {
		defaultFormat = "text"
	}
	defaultOutput := strings.TrimSpace(settings.Output)

	if len(items) == 0 {
		return []stackTarget{{
			dir:    defaultDir,
			format: defaultFormat,
			output: defaultOutput,
		}}
	}

	targets := make([]stackTarget, 0, len(items))
	for _, item := range items {
		dir := firstNonEmpty(item.Path, item.ID, firstSliceValue(item.Packages), defaultDir)
		format := firstNonEmpty(item.Format, defaultFormat)
		output := firstNonEmpty(item.Output, defaultOutput)
		targets = append(targets, stackTarget{
			dir:    dir,
			format: format,
			output: output,
		})
	}
	return targets
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstSliceValue(values []string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (p *StackDetectorPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []StackDetectorItem, settings StackDetectorSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "tool-stackdetector",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}

	switch targetCommand {
	case "detect", "analyze":
		desc.AlreadySatisfied = true
		return desc, nil
	case "report":
		targets := resolveTargets(items, settings)
		for _, target := range targets {
			if target.output != "" {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionFile,
					Target: target.output,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Write %s stack report for %s to %s", target.format, target.dir, target.output),
				})
			}
		}
		if len(desc.Actions) == 0 {
			desc.AlreadySatisfied = true
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}
