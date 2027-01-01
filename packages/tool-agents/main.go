package main

import (
	"context"
	"errors"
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
		desc.Notes = append(desc.Notes, ap.UnclearMessages...)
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
		for _, msg := range ap.UnclearMessages {
			if _, err := fmt.Fprintf(p.out, "%s\n", msg); err != nil {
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
				if diff := UnifiedDiff(fp.Path, redactDiffContentFor(fp.Before, diffFileKindForPath(fp.Path), ap.Agent), redactDiffContentFor(fp.After, diffFileKindForPath(fp.Path), ap.Agent)); diff != "" {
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
				if diff := UnifiedDiff(target, redactDiffContentFor(md.Before, diffFileKindForPath(md.Path), md.Agent), redactDiffContentFor(md.After, diffFileKindForPath(md.Path), md.Agent)); diff != "" {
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
// each succeeded file write and each succeeded MCP CLI command. Before
// renaming a file whose ownership changes, it records a pending entry with
// before/after file stamps so the next run can verify whether the write landed.
// Before each Claude MCP CLI command, it records a per-server pending entry
// with normalized definition hashes. If a file has unclear ownership, that file
// (or Claude MCP section) is left unchanged, its unclear entries leave DevEx's
// ownership, remaining files and agents still finish, and apply returns an error.
func (p *AgentsPlugin) applyPlan(ctx context.Context, plan PlanResult) ([]sdk.Result, error) {
	committed := plan.InitialState.clone()
	saveCommitted := func(agent string, state AgentManagedState) error {
		committed.setAgent(agent, state)
		return saveManagedState(plan.StatePath, committed)
	}

	results := make([]sdk.Result, 0, len(plan.Agents))
	var unclearErrs []string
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
		for _, path := range ap.ForgetPaths {
			cur = cur.forgetPath(path)
		}
		next, hasNext := plan.NextState.Agents[ap.Agent]
		var status strings.Builder
		var changes []sdk.Change

		for _, fp := range ap.Files {
			if err := ctx.Err(); err != nil {
				_, _ = io.WriteString(p.out, status.String())
				return results, err
			}
			var (
				afterFP        AgentManagedState
				fpStateChanges bool
				wrotePending   bool
				beforeRename   func(string) error
			)
			if fp.TracksOwnership && !fp.KeepStateAsIs {
				afterFP = cur.withPathOwnership(fp.ResolvedPath, fp.NextOwnership)
				fpStateChanges = !cur.equal(afterFP)
				if fpStateChanges && fp.Action != actionUnchanged {
					beforeRename = func(afterStamp string) error {
						pendingState := committed.clone()
						agentPending := cur.withPathOwnership(fp.ResolvedPath, fp.CurrentOwnership).withPending(fp.ResolvedPath, PendingFileOwnership{
							Before:        fp.BeforeStamp,
							After:         afterStamp,
							PathOwnership: fp.NextOwnership,
						})
						pendingState.setAgent(ap.Agent, agentPending)
						if err := saveManagedState(plan.StatePath, pendingState); err != nil {
							return err
						}
						wrotePending = true
						return nil
					}
				}
			}
			backupPath, err := applyFilePlan(fp, beforeRename)
			if err != nil {
				_, _ = io.WriteString(p.out, status.String())
				if wrotePending {
					if saveErr := saveManagedState(plan.StatePath, committed); saveErr != nil {
						return results, fmt.Errorf("%w; also failed to restore managed state: %v", err, saveErr) //nolint:errorlint // the first error is wrapped; the second is only shown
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

		mcpStatus, mcpChanges, mcpErr := p.applyAgentMCP(ctx, ap, plan.StatePath, committed, &cur, saveCommitted)
		status.WriteString(mcpStatus)
		changes = append(changes, mcpChanges...)
		if mcpErr != nil {
			_, _ = io.WriteString(p.out, status.String())
			return results, mcpErr
		}

		saved, hadSaved := committed.Agents[ap.Agent]
		if hadSaved != hasNext || !saved.equal(next) {
			if err := saveCommitted(ap.Agent, next); err != nil {
				return results, err
			}
		}
		for _, msg := range ap.UnclearMessages {
			fmt.Fprintf(&status, "%s\n", msg)
		}
		// Report only after ownership matches the files, so a failing output
		// stream can never undo the record of a write that happened.
		if _, err := io.WriteString(p.out, status.String()); err != nil {
			return results, err
		}

		if len(ap.UnclearMessages) > 0 {
			errMsg := strings.Join(ap.UnclearMessages, "; ")
			unclearErrs = append(unclearErrs, ap.UnclearMessages...)
			results = append(results, sdk.Result{
				Item:    ap.Agent,
				Status:  sdk.StatusFailed,
				Changes: changes,
				Error:   errMsg,
			})
			continue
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
	if len(unclearErrs) > 0 {
		return results, errors.New(strings.Join(unclearErrs, "\n"))
	}
	return results, nil
}

func (p *AgentsPlugin) applyAgentMCP(
	ctx context.Context,
	ap AgentPlan,
	statePath string,
	committed ManagedState,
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

	curMCP := slices.Clone(ap.MCPStartOwned)
	for _, act := range ap.MCPActions {
		if err := ctx.Err(); err != nil {
			return status.String(), changes, err
		}
		pendingAgent := cur.withClaudeMCP(ap.MCPConfigPath, curMCP, map[string]PendingClaudeServer{
			act.ServerName: {
				BeforeHash: act.BeforeHash,
				AfterHash:  act.AfterHash,
				AfterOwned: act.Kind == "add",
			},
		})
		pendingState := committed.clone()
		pendingState.setAgent(ap.Agent, pendingAgent)
		if saveErr := saveManagedState(statePath, pendingState); saveErr != nil {
			return status.String(), changes, saveErr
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
		*cur = cur.withClaudeMCP(ap.MCPConfigPath, curMCP, nil)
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
