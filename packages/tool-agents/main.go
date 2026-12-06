package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// AgentsPlugin renders declarative DevEx coding-agent configuration into native
// files for Claude Code, OpenAI Codex CLI, Gemini CLI, and OpenCode.
type AgentsPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[AgentSpec, Spec]
	env      Env
	out      io.Writer
}

// NewAgentsPlugin creates a new tool-agents plugin with default host lookups.
func NewAgentsPlugin() *AgentsPlugin {
	return NewAgentsPluginWithDeps(DefaultEnv(), os.Stdout)
}

// NewAgentsPluginWithDeps creates a tool-agents plugin with injectable host
// environment lookups and output stream for testing.
func NewAgentsPluginWithDeps(env Env, out io.Writer) *AgentsPlugin {
	if out == nil {
		out = os.Stdout
	}
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "tool-agents",
		Version:     version,
		Description: "Declarative configuration renderer for coding agents (Claude Code, Codex, Gemini CLI, OpenCode)",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"agents", "ai", "claude", "codex", "gemini", "opencode", "configuration"},
		Provides:    []string{"agents"},
		Roles:       []string{"agents"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        "diff",
				Description: "Preview changes to native coding-agent configuration files",
				Usage:       "Preview changes from resolved agent settings/items without writing files",
			},
			{
				Name:        "apply",
				Description: "Render and apply declarative configuration to installed coding agents",
				Usage:       "Apply resolved agent settings/items (honors options.dry_run)",
			},
		},
	}

	plugin := &AgentsPlugin{
		BasePlugin: sdk.NewBasePlugin(info),
		env:        env.normalize(),
		out:        out,
	}
	plugin.initProvider(info)
	return plugin
}

func (p *AgentsPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[AgentSpec, Spec](info)
	prov.Handle("diff", p.handleDiff)
	prov.Handle("apply", p.handleApply)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *AgentsPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *AgentsPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *AgentsPlugin) resolveRequestSpec(req sdk.Request) (Spec, error) {
	hasSettings := len(req.Settings) > 0 && string(req.Settings) != "null"
	if hasSettings {
		spec, err := ParseSpec(req.Settings)
		if err != nil {
			return Spec{}, err
		}
		if len(spec.Agents) > 0 || len(req.Items) == 0 {
			return spec, nil
		}
	}
	if len(req.Items) > 0 {
		agents := make([]AgentSpec, 0, len(req.Items))
		for i, raw := range req.Items {
			agent, err := ParseAgentSpec(raw)
			if err != nil {
				return Spec{}, fmt.Errorf("items[%d]: %w", i, err)
			}
			agents = append(agents, agent)
		}
		spec := Spec{Agents: agents}
		if err := spec.Validate(); err != nil {
			return Spec{}, err
		}
		return spec, nil
	}
	return Spec{}, nil
}

func (p *AgentsPlugin) handleDiff(ctx context.Context, cc *sdk.CommandContext, _ []AgentSpec, _ Spec) ([]sdk.Result, error) {
	return p.executePlan(ctx, cc.Request, true)
}

func (p *AgentsPlugin) handleApply(ctx context.Context, cc *sdk.CommandContext, _ []AgentSpec, _ Spec) ([]sdk.Result, error) {
	return p.executePlan(ctx, cc.Request, cc.Options.DryRun)
}

func (p *AgentsPlugin) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, _ []AgentSpec, _ Spec) (sdk.Description, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Description{}, err
	}
	if targetCommand != "apply" && targetCommand != "diff" {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	spec, err := p.resolveRequestSpec(cc.Request)
	if err != nil {
		return sdk.Description{}, err
	}
	plan, err := BuildPlan(spec, p.env)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	for _, ap := range plan.Agents {
		if ap.Skipped {
			desc.Notes = append(desc.Notes, fmt.Sprintf("skipped (%s): %s", ap.Reason, ap.Agent))
			continue
		}
		desc.Notes = append(desc.Notes, ap.Warnings...)
		for _, fp := range ap.Files {
			if fp.Action == actionUnchanged {
				continue
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: fp.Path,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("%s %s configuration", diffStatusLabel(fp.Action), ap.Agent),
			})
		}
		for _, md := range ap.MCPDiffs {
			if md.Action == actionUnchanged {
				continue
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: md.Path + " (mcpServers)",
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("%s %s MCP servers", diffStatusLabel(md.Action), ap.Agent),
			})
		}
		if ap.MCPNotice != "" {
			desc.Notes = append(desc.Notes, ap.MCPNotice)
		}
	}
	if len(desc.Actions) == 0 {
		desc.AlreadySatisfied = true
	}
	return desc, nil
}

func (p *AgentsPlugin) executePlan(ctx context.Context, req sdk.Request, dryRun bool) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	spec, err := p.resolveRequestSpec(req)
	if err != nil {
		return nil, err
	}
	plan, err := BuildPlan(spec, p.env)
	if err != nil {
		return nil, err
	}
	if dryRun {
		return p.printDiff(plan)
	}
	return p.applyPlan(ctx, plan)
}

func (p *AgentsPlugin) printDiff(plan PlanResult) ([]sdk.Result, error) {
	results := make([]sdk.Result, 0, len(plan.Agents))
	for _, ap := range plan.Agents {
		if ap.Skipped {
			if _, err := fmt.Fprintf(p.out, "skipped (%s): %s\n", ap.Reason, ap.Agent); err != nil {
				return results, err
			}
			results = append(results, sdk.Result{
				Item:   ap.Agent,
				Status: sdk.StatusSkipped,
			})
			continue
		}
		for _, w := range ap.Warnings {
			if _, err := fmt.Fprintf(p.out, "%s\n", w); err != nil {
				return results, err
			}
		}
		hasChanges := false
		for _, fp := range ap.Files {
			label := diffStatusLabel(fp.Action)
			if _, err := fmt.Fprintf(p.out, "%s: %s\n", label, fp.Path); err != nil {
				return results, err
			}
			if fp.Action != actionUnchanged {
				hasChanges = true
				if diff := UnifiedDiff(fp.Path, redactDiffContentFor(fp.Before, isJSONCPath(fp.Path)), redactDiffContentFor(fp.After, isJSONCPath(fp.Path))); diff != "" {
					if _, err := io.WriteString(p.out, diff); err != nil {
						return results, err
					}
				}
			}
		}
		if ap.MCPNotice != "" {
			if _, err := fmt.Fprintf(p.out, "%s\n", ap.MCPNotice); err != nil {
				return results, err
			}
		}
		for _, md := range ap.MCPDiffs {
			label := diffStatusLabel(md.Action)
			target := md.Path + " (mcpServers)"
			if _, err := fmt.Fprintf(p.out, "%s: %s\n", label, target); err != nil {
				return results, err
			}
			if md.Action != actionUnchanged {
				hasChanges = true
				if diff := UnifiedDiff(target, redactDiffContentFor(md.Before, isJSONCPath(md.Path)), redactDiffContentFor(md.After, isJSONCPath(md.Path))); diff != "" {
					if _, err := io.WriteString(p.out, diff); err != nil {
						return results, err
					}
				}
			}
		}
		status := sdk.StatusAlreadyInstalled
		if hasChanges {
			status = sdk.StatusPlanned
		}
		results = append(results, sdk.Result{
			Item:   ap.Agent,
			Status: status,
		})
	}
	return results, nil
}

// applyPlan writes one agent at a time and checkpoints managed ownership after
// each succeeded file write and each succeeded MCP CLI command. While a file
// with ownership changes is being replaced, state temporarily holds the union
// of old and new entries so neither an addition nor a removal loses its owner
// if the process stops mid-write. If a later step for the same agent fails,
// ownership for every earlier step that succeeded remains persisted.
func (p *AgentsPlugin) applyPlan(ctx context.Context, plan PlanResult) ([]sdk.Result, error) {
	committed := plan.InitialState.clone()
	saveCommitted := func(agent string, state AgentManagedState) error {
		if state.isEmpty() {
			delete(committed.Agents, agent)
		} else {
			committed.Agents[agent] = state.clone()
		}
		return SaveManagedState(plan.StatePath, committed)
	}

	results := make([]sdk.Result, 0, len(plan.Agents))
	for _, ap := range plan.Agents {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		if ap.Skipped {
			if _, err := fmt.Fprintf(p.out, "skipped (%s): %s\n", ap.Reason, ap.Agent); err != nil {
				return results, err
			}
			results = append(results, sdk.Result{
				Item:   ap.Agent,
				Status: sdk.StatusSkipped,
			})
			continue
		}
		for _, w := range ap.Warnings {
			if _, err := fmt.Fprintf(p.out, "%s\n", w); err != nil {
				return results, err
			}
		}

		cur := committed.Agents[ap.Agent].clone()
		next, hasNext := plan.NextState.Agents[ap.Agent]
		var status strings.Builder
		var changes []sdk.Change

		for _, fp := range ap.Files {
			if err := ctx.Err(); err != nil {
				_, _ = io.WriteString(p.out, status.String())
				return results, err
			}
			afterFP := cur.clone()
			if fp.OwnsPermissions {
				afterFP.Allow = slices.Clone(next.Allow)
				afterFP.Deny = slices.Clone(next.Deny)
				afterFP.Permissions = slices.Clone(next.Permissions)
				afterFP.PresetPermissions = slices.Clone(next.PresetPermissions)
			}
			if fp.OwnsMCP {
				afterFP.MCPOwned = cloneMCPOwned(next.MCPOwned)
			}
			fpStateChanges := !cur.equal(afterFP)
			wrotePending := false
			if fpStateChanges && fp.Action != actionUnchanged {
				pending := committed.clone()
				pending = pending.union(ManagedState{Agents: map[string]AgentManagedState{ap.Agent: afterFP}})
				if err := SaveManagedState(plan.StatePath, pending); err != nil {
					_, _ = io.WriteString(p.out, status.String())
					return results, err
				}
				wrotePending = true
			}
			backupPath, err := applyFilePlan(fp)
			if err != nil {
				_, _ = io.WriteString(p.out, status.String())
				if wrotePending {
					if saveErr := SaveManagedState(plan.StatePath, committed); saveErr != nil {
						return results, fmt.Errorf("%w; also failed to restore managed state: %v", err, saveErr)
					}
				}
				return results, err
			}
			label := applyStatusLabel(fp.Action)
			if backupPath != "" {
				fmt.Fprintf(&status, "%s: %s (backup: %s)\n", label, fp.Path, backupPath)
			} else {
				fmt.Fprintf(&status, "%s: %s\n", label, fp.Path)
			}
			if fp.Action != actionUnchanged {
				detail := map[string]any{"agent": ap.Agent}
				if backupPath != "" {
					detail["backup"] = backupPath
				}
				changes = append(changes, sdk.Change{
					Kind:   "file",
					Action: label,
					Name:   fp.Path,
					Detail: detail,
				})
			}
			if fpStateChanges {
				cur = afterFP
				if err := saveCommitted(ap.Agent, cur); err != nil {
					_, _ = io.WriteString(p.out, status.String())
					return results, err
				}
			}
		}

		mcpStatus, mcpChanges, mcpErr := p.applyAgentMCP(ctx, ap, &cur, saveCommitted)
		status.WriteString(mcpStatus)
		changes = append(changes, mcpChanges...)
		if mcpErr != nil {
			_, _ = io.WriteString(p.out, status.String())
			return results, mcpErr
		}

		_, hadCur := committed.Agents[ap.Agent]
		if hadCur != hasNext || !cur.equal(next) {
			if err := saveCommitted(ap.Agent, next); err != nil {
				return results, err
			}
		}
		// Report only after ownership matches the files, so a failing output
		// stream can never undo the record of a write that happened.
		if _, err := io.WriteString(p.out, status.String()); err != nil {
			return results, err
		}

		resStatus := sdk.StatusAlreadyInstalled
		if len(changes) > 0 {
			resStatus = sdk.StatusInstalled
		}
		results = append(results, sdk.Result{
			Item:    ap.Agent,
			Status:  resStatus,
			Changes: changes,
		})
	}
	return results, nil
}

func (p *AgentsPlugin) applyAgentMCP(
	ctx context.Context,
	ap AgentPlan,
	cur *AgentManagedState,
	saveCommitted func(agent string, state AgentManagedState) error,
) (string, []sdk.Change, error) {
	var status strings.Builder
	var changes []sdk.Change
	if ap.MCPNotice != "" {
		fmt.Fprintf(&status, "%s\n", ap.MCPNotice)
	}
	if len(ap.MCPDiffs) == 0 && len(ap.MCPActions) == 0 {
		return status.String(), nil, nil
	}

	var backupPath string
	if len(ap.MCPActions) > 0 && len(ap.MCPDiffs) > 0 && ap.MCPDiffs[0].Exists {
		targetPath := ap.MCPDiffs[0].Path
		resolved, err := resolveWriteTarget(targetPath)
		if err != nil {
			return status.String(), nil, err
		}
		original, readErr := os.ReadFile(resolved)
		if readErr != nil {
			return status.String(), nil, fmt.Errorf("read %q for backup: %w", targetPath, readErr)
		}
		backupPath, err = ensureOneTimeBackup(resolved, original, os.FileMode(ap.MCPDiffs[0].Mode))
		if err != nil {
			return status.String(), nil, err
		}
	}

	curMCP := slices.Clone(prevMCPServersForPath(*cur, ap.MCPConfigPath))
	for _, act := range ap.MCPActions {
		if err := ctx.Err(); err != nil {
			return status.String(), changes, err
		}
		out, err := p.env.RunCommand(ctx, act.Binary, act.Args...)
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return status.String(), changes, fmt.Errorf("%s mcp %s %q failed: %s: %w", ap.Agent, act.Kind, act.ServerName, detail, err)
			}
			return status.String(), changes, fmt.Errorf("%s mcp %s %q failed: %w", ap.Agent, act.Kind, act.ServerName, err)
		}
		switch act.Kind {
		case "add":
			curMCP = uniqueStrings(append(curMCP, act.ServerName))
		case "remove":
			curMCP = slices.DeleteFunc(curMCP, func(name string) bool { return name == act.ServerName })
		}
		changes = append(changes, sdk.Change{
			Kind:   "mcp",
			Action: act.Kind,
			Name:   act.ServerName,
			Detail: map[string]any{"agent": ap.Agent},
		})
		cur.MCPOwned = withMCPOwnedForPath(cur.MCPOwned, ap.MCPConfigPath, curMCP)
		if saveErr := saveCommitted(ap.Agent, *cur); saveErr != nil {
			return status.String(), changes, saveErr
		}
	}

	for _, md := range ap.MCPDiffs {
		label := applyStatusLabel(md.Action)
		target := md.Path + " (mcpServers)"
		if backupPath != "" {
			fmt.Fprintf(&status, "%s: %s (backup: %s)\n", label, target, backupPath)
		} else {
			fmt.Fprintf(&status, "%s: %s\n", label, target)
		}
	}
	return status.String(), changes, nil
}

func diffStatusLabel(action fileAction) string {
	switch action {
	case actionCreate:
		return "created"
	case actionUpdate:
		return "changed"
	case actionDelete:
		return "deleted"
	default:
		return "unchanged"
	}
}

func applyStatusLabel(action fileAction) string {
	switch action {
	case actionCreate:
		return "created"
	case actionUpdate:
		return "updated"
	case actionDelete:
		return "deleted"
	default:
		return "unchanged"
	}
}

func main() {
	sdk.Serve(NewAgentsPlugin())
}
