package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/tailscale/hujson"
)

const (
	instructionsFileMode os.FileMode = 0o644
	settingsFileMode     os.FileMode = 0o600
	codexRulesHeader                 = "# Managed by DevEx. Changes to this file are overwritten.\n"
)

// Env injects host environment lookups so planning and rendering are testable
// inside an isolated temporary HOME.
type Env struct {
	HomeDir    func() (string, error)
	Getenv     func(string) string
	LookPath   func(string) (string, error)
	StateDir   func(home string) string
	RunCommand func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// DefaultEnv returns the host environment implementation.
func DefaultEnv() Env {
	return Env{
		HomeDir:  os.UserHomeDir,
		Getenv:   os.Getenv,
		LookPath: exec.LookPath,
		StateDir: func(home string) string {
			return sdk.PathsForHome(home).State
		},
		RunCommand: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		},
	}
}

func (e Env) normalize() Env {
	def := DefaultEnv()
	if e.HomeDir == nil {
		e.HomeDir = def.HomeDir
	}
	if e.Getenv == nil {
		e.Getenv = def.Getenv
	}
	if e.LookPath == nil {
		e.LookPath = def.LookPath
	}
	if e.StateDir == nil {
		e.StateDir = def.StateDir
	}
	if e.RunCommand == nil {
		e.RunCommand = def.RunCommand
	}
	return e
}

// AgentPlan holds the planned file and command operations for a single agent.
type AgentPlan struct {
	Agent           string
	Skipped         bool
	Reason          string
	Files           []FilePlan
	MCPDiffs        []MCPDiffPlan
	MCPActions      []MCPCommandAction
	MCPStartOwned   []string
	MCPNotice       string
	MCPConfigPath   string
	Warnings        []string
	UnclearMessages []string
	// ForgetPaths are config files that are gone. DevEx drops its ownership of
	// them with the first save, so a file the user recreates is theirs.
	ForgetPaths []string
}

// PlanResult contains all planned agent operations plus updated managed state.
type PlanResult struct {
	Agents       []AgentPlan
	StatePath    string
	InitialState ManagedState
	NextState    ManagedState
}

// ResolveAgentConfigDir returns the resolved user-level configuration directory
// for an agent, honouring vendor-documented environment overrides.
func ResolveAgentConfigDir(agent, home string, getenv func(string) string) string {
	switch agent {
	case AgentClaude:
		if dir := strings.TrimSpace(getenv("CLAUDE_CONFIG_DIR")); dir != "" {
			return filepath.Clean(dir)
		}
		return filepath.Join(home, ".claude")
	case AgentCodex:
		if dir := strings.TrimSpace(getenv("CODEX_HOME")); dir != "" {
			return filepath.Clean(dir)
		}
		return filepath.Join(home, ".codex")
	case AgentGemini:
		if base := strings.TrimSpace(getenv("GEMINI_CLI_HOME")); base != "" {
			return filepath.Join(filepath.Clean(base), ".gemini")
		}
		return filepath.Join(home, ".gemini")
	case AgentOpenCode:
		if dir := strings.TrimSpace(getenv("OPENCODE_CONFIG_DIR")); dir != "" {
			return filepath.Clean(dir)
		}
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
			return filepath.Join(filepath.Clean(xdg), "opencode")
		}
		return filepath.Join(home, ".config", "opencode")
	default:
		return ""
	}
}

func agentBinaryName(agent string) string {
	switch agent {
	case AgentClaude:
		return "claude"
	case AgentCodex:
		return "codex"
	case AgentGemini:
		return "gemini"
	case AgentOpenCode:
		return "opencode"
	default:
		return ""
	}
}

func isAgentInstalled(agent, configDir string, env Env) bool {
	if bin := agentBinaryName(agent); bin != "" {
		if _, err := env.LookPath(bin); err == nil {
			return true
		}
	}
	if info, err := os.Stat(configDir); err == nil && info.IsDir() {
		return true
	}
	return false
}

// BuildPlan computes all file diffs and state transitions without writing
// anything to disk.
func BuildPlan(spec Spec, env Env) (PlanResult, error) {
	env = env.normalize()
	if err := spec.Validate(); err != nil {
		return PlanResult{}, err
	}

	home, err := env.HomeDir()
	if err != nil {
		return PlanResult{}, fmt.Errorf("resolve home directory: %w", err)
	}

	statePath := filepath.Join(env.StateDir(home), "agents", "managed.json")
	initialState, err := LoadManagedState(statePath)
	if err != nil {
		return PlanResult{}, err
	}
	nextState := initialState.clone()

	result := PlanResult{
		Agents:       make([]AgentPlan, 0, len(spec.Agents)),
		StatePath:    statePath,
		InitialState: initialState,
		NextState:    nextState,
	}

	for _, agent := range spec.Agents {
		configDir := ResolveAgentConfigDir(agent.Name, home, env.Getenv)
		if !isAgentInstalled(agent.Name, configDir, env) {
			result.Agents = append(result.Agents, AgentPlan{
				Agent:   agent.Name,
				Skipped: true,
				Reason:  "not installed",
			})
			continue
		}

		prevAgentState := initialState.Agents[agent.Name]
		var (
			agentPlan AgentPlan
			nextAgent AgentManagedState
			planErr   error
		)
		switch agent.Name {
		case AgentClaude:
			agentPlan, nextAgent, planErr = planClaude(agent, configDir, home, env, prevAgentState)
		case AgentCodex:
			agentPlan, nextAgent, planErr = planCodex(agent, configDir, prevAgentState)
		case AgentGemini:
			agentPlan, nextAgent, planErr = planGemini(agent, configDir, prevAgentState)
		case AgentOpenCode:
			agentPlan, nextAgent, planErr = planOpenCode(agent, configDir, prevAgentState)
		default:
			planErr = fmt.Errorf("unsupported agent %q", agent.Name)
		}
		if planErr != nil {
			return PlanResult{}, fmt.Errorf("%s: %w", agent.Name, planErr)
		}

		if nextAgent.isEmpty() {
			delete(nextState.Agents, agent.Name)
		} else {
			nextState.Agents[agent.Name] = nextAgent
		}

		agentPlan.Agent = agent.Name
		result.Agents = append(result.Agents, agentPlan)
	}

	result.NextState = nextState
	return result, nil
}

func planInstructionsFile(agent, path, instructions string) (*FilePlan, error) {
	before, exists, mode, err := readExistingFile(path, instructionsFileMode)
	if err != nil {
		return nil, err
	}
	after, changed, err := RenderManagedBlock(before, exists, instructions)
	if err != nil {
		return nil, fmt.Errorf("instructions file %q: %w", path, err)
	}
	if !exists && !changed {
		return nil, nil
	}
	action := actionUnchanged
	if changed {
		if exists {
			action = actionUpdate
		} else {
			action = actionCreate
		}
	}
	return &FilePlan{
		Agent:  agent,
		Path:   path,
		Action: action,
		Before: before,
		After:  after,
		Mode:   mode,
		Exists: exists,
	}, nil
}

func planClaude(spec AgentSpec, configDir, home string, env Env, prev AgentManagedState) (AgentPlan, AgentManagedState, error) {
	var plan AgentPlan
	nextState := prev.clone()

	if fp, err := planInstructionsFile(AgentClaude, filepath.Join(configDir, "CLAUDE.md"), spec.Instructions); err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	} else if fp != nil {
		plan.Files = append(plan.Files, *fp)
	}

	desiredAllow := make([]string, 0, len(spec.AllowedCommands))
	for _, cmd := range spec.AllowedCommands {
		desiredAllow = append(desiredAllow, formatClaudeBashRule(cmd))
	}
	desiredDeny := make([]string, 0, len(spec.DeniedCommands))
	for _, cmd := range spec.DeniedCommands {
		desiredDeny = append(desiredDeny, formatClaudeBashRule(cmd))
	}

	settingsPath := filepath.Join(configDir, "settings.json")
	resolvedSettingsPath, err := resolveCanonicalWriteTarget(settingsPath)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	before, exists, mode, beforeStamp, err := readExistingFileWithStamp(settingsPath, settingsFileMode)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}

	committedOwn, pendingOwn, unsure := reconcilePathStamp(prev, resolvedSettingsPath, beforeStamp)
	prevPerms := committedOwn.Permissions
	hasSettingsWork := spec.Model != "" || spec.Preset != "" ||
		len(desiredAllow) > 0 || len(desiredDeny) > 0 ||
		len(prevPerms.Allow) > 0 || len(prevPerms.Deny) > 0 ||
		(unsure && (len(pendingOwn.Permissions.Allow) > 0 || len(pendingOwn.Permissions.Deny) > 0))

	if exists || hasSettingsWork {
		var doc *jsonObject
		if exists {
			doc, err = ParseJSONObject([]byte(before), settingsPath)
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, err
			}
		} else {
			doc = &jsonObject{}
		}
		origDoc := doc.Clone()
		if prev.hasPathState(resolvedSettingsPath) {
			if err := hiddenSectionError(settingsPath, doc.DuplicateKeys, "/permissions", "/permissions/allow", "/permissions/deny"); err != nil {
				return AgentPlan{}, AgentManagedState{}, err
			}
		}

		var existingAllow, existingDeny []string
		if rawPerms, ok := doc.Get("permissions"); ok {
			if permsObj, isObj := rawPerms.(*jsonObject); isObj {
				if len(desiredAllow) > 0 || len(prevPerms.Allow) > 0 || len(pendingOwn.Permissions.Allow) > 0 {
					existingAllow, _, err = permsObj.GetStringArray("allow")
					if err != nil {
						return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: permissions.%w", settingsPath, err)
					}
				}
				if len(desiredDeny) > 0 || len(prevPerms.Deny) > 0 || len(pendingOwn.Permissions.Deny) > 0 {
					existingDeny, _, err = permsObj.GetStringArray("deny")
					if err != nil {
						return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: permissions.%w", settingsPath, err)
					}
				}
			}
		}

		certainAllow, unclearAllow := reconcileStringList(prevPerms.Allow, pendingOwn.Permissions.Allow, existingAllow, unsure)
		certainDeny, unclearDeny := reconcileStringList(prevPerms.Deny, pendingOwn.Permissions.Deny, existingDeny, unsure)

		if spec.Model != "" {
			doc.Set("model", newJSONString(spec.Model))
		}

		needPermissions := spec.Preset != "" || len(desiredAllow) > 0 || len(desiredDeny) > 0 || len(certainAllow) > 0 || len(certainDeny) > 0
		var ownedAllow, ownedDeny []string
		if needPermissions {
			perms, err := doc.EnsureObject("permissions")
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", settingsPath, err)
			}
			if spec.Preset != "" {
				defaultMode, err := claudePresetMode(spec.Preset)
				if err != nil {
					return AgentPlan{}, AgentManagedState{}, err
				}
				perms.Set("defaultMode", newJSONString(defaultMode))
			}
			if len(desiredAllow) > 0 || len(certainAllow) > 0 {
				existingAllow, _, err := perms.GetStringArray("allow")
				if err != nil {
					return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: permissions.%w", settingsPath, err)
				}
				ownedAllow = OwnedEntries(existingAllow, certainAllow, desiredAllow)
				merged := MergeStringList(existingAllow, certainAllow, desiredAllow)
				perms.SetStringArray("allow", merged)
			}
			if len(desiredDeny) > 0 || len(certainDeny) > 0 {
				existingDeny, _, err := perms.GetStringArray("deny")
				if err != nil {
					return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: permissions.%w", settingsPath, err)
				}
				ownedDeny = OwnedEntries(existingDeny, certainDeny, desiredDeny)
				merged := MergeStringList(existingDeny, certainDeny, desiredDeny)
				perms.SetStringArray("deny", merged)
			}
		}

		fp := buildJSONFilePlan(AgentClaude, settingsPath, before, exists, mode, origDoc, doc)
		fp.ResolvedPath = resolvedSettingsPath
		fp.BeforeStamp = beforeStamp
		fp.TracksOwnership = true
		fp.CurrentOwnership = PathOwnership{
			Permissions: PermissionOwnership{Allow: certainAllow, Deny: certainDeny},
		}

		if len(unclearAllow) > 0 || len(unclearDeny) > 0 {
			allDesired := allInSlice(unclearAllow, desiredAllow) && allInSlice(unclearDeny, desiredDeny)
			if allDesired && fp.Action == actionUnchanged {
				fp.KeepStateAsIs = true
			} else {
				fp.Action = actionUnchanged
				fp.After = before
				fp.NextOwnership = fp.CurrentOwnership
				nextState = nextState.withPathOwnership(resolvedSettingsPath, fp.CurrentOwnership)
				var entries []string
				for _, e := range unclearAllow {
					entries = append(entries, fmt.Sprintf("permissions.allow %q", e))
				}
				for _, e := range unclearDeny {
					entries = append(entries, fmt.Sprintf("permissions.deny %q", e))
				}
				plan.UnclearMessages = append(plan.UnclearMessages, formatUnclearMessage(AgentClaude, settingsPath, entries))
			}
		} else {
			if fp.Action != actionUnchanged && len(origDoc.DuplicateKeys) > 0 {
				return AgentPlan{}, AgentManagedState{}, duplicateKeyError(settingsPath, origDoc.DuplicateKeys[0])
			}
			own := PathOwnership{
				Permissions: PermissionOwnership{
					Allow: ownedAllow,
					Deny:  ownedDeny,
				},
			}
			fp.NextOwnership = own
			nextState = nextState.withPathOwnership(resolvedSettingsPath, own)
		}
		plan.Files = append(plan.Files, fp)
	} else {
		nextState = nextState.forgetPath(resolvedSettingsPath)
	}

	mcpDiff, mcpActions, mcpNotice, mcpStartOwned, ownedMCP, resolvedMCPPath, mcpSkipped, mcpUnclear, mcpWarnings, err := planClaudeMCP(spec.MCPServers, home, env, prev)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	if mcpDiff != nil {
		plan.MCPDiffs = append(plan.MCPDiffs, *mcpDiff)
	}
	plan.MCPActions = mcpActions
	plan.MCPStartOwned = mcpStartOwned
	plan.MCPNotice = mcpNotice
	plan.MCPConfigPath = resolvedMCPPath
	plan.Warnings = append(plan.Warnings, mcpWarnings...)
	if mcpUnclear != "" {
		plan.UnclearMessages = append(plan.UnclearMessages, mcpUnclear)
	}

	if !mcpSkipped {
		nextState = nextState.withClaudeMCP(resolvedMCPPath, ownedMCP, nil)
	}
	return plan, nextState, nil
}

func planCodex(spec AgentSpec, configDir string, prev AgentManagedState) (AgentPlan, AgentManagedState, error) {
	var plan AgentPlan
	nextState := prev.clone()

	if fp, err := planInstructionsFile(AgentCodex, filepath.Join(configDir, "AGENTS.md"), spec.Instructions); err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	} else if fp != nil {
		plan.Files = append(plan.Files, *fp)
	}

	configPath := filepath.Join(configDir, "config.toml")
	resolvedConfigPath, err := resolveCanonicalWriteTarget(configPath)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	updates := map[string]string{}
	orderedKeys := []string{"model", "approval_policy", "sandbox_mode"}
	if spec.Model != "" {
		updates["model"] = spec.Model
	}
	if spec.Preset != "" {
		approvalPolicy, sandboxMode, err := codexPresetModes(spec.Preset)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
		updates["approval_policy"] = approvalPolicy
		updates["sandbox_mode"] = sandboxMode
	}

	desiredMCP := make(map[string]CodexMCPTable, len(spec.MCPServers))
	desiredOrder := make([]string, 0, len(spec.MCPServers))
	for _, srv := range spec.MCPServers {
		tbl, err := buildCodexMCPTable(srv)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
		desiredMCP[srv.Name] = tbl
		desiredOrder = append(desiredOrder, srv.Name)
	}

	beforeTOML, existsTOML, modeTOML, beforeStamp, err := readExistingFileWithStamp(configPath, settingsFileMode)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	var parsedTOML map[string]any
	var tomlParseErr error
	if existsTOML && strings.TrimSpace(beforeTOML) != "" {
		if _, tomlParseErr = toml.Decode(beforeTOML, &parsedTOML); tomlParseErr == nil {
			plan.Warnings = append(plan.Warnings, scanCodexMCPServers(configPath, parsedTOML)...)
		}
	}

	committedOwn, pendingOwn, unsure := reconcilePathStamp(prev, resolvedConfigPath, beforeStamp)
	if unsure && tomlParseErr != nil {
		return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: parse TOML: %w", configPath, tomlParseErr)
	}
	presentInTOML := func(name string) bool {
		servers, ok := parsedTOML["mcp_servers"].(map[string]any)
		if !ok {
			return false
		}
		_, exists := servers[name]
		return exists
	}
	certainMCP, unclearMCP := reconcileMCPNames(committedOwn.MCP, pendingOwn.MCP, presentInTOML, unsure)

	var remainingUnclearMCP []string
	for _, name := range unclearMCP {
		if _, wanted := desiredMCP[name]; !wanted {
			remainingUnclearMCP = append(remainingUnclearMCP, name)
		}
	}

	hasTOMLWork := len(updates) > 0 || len(desiredMCP) > 0 || len(certainMCP) > 0 || len(remainingUnclearMCP) > 0
	if existsTOML || hasTOMLWork {
		afterTOML := beforeTOML
		var ownedMCP []string
		// Run edits to surface any conflict on desired unclear servers (Section 2 bullet 1)
		// and compute the resulting file when there are no remaining unclear servers.
		if len(updates) > 0 {
			afterTOML, _, err = EditTOMLTopLevelStrings(afterTOML, updates, orderedKeys)
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", configPath, err)
			}
		}
		if len(desiredMCP) > 0 || len(certainMCP) > 0 {
			afterTOML, _, ownedMCP, err = EditTOMLMCPServers(afterTOML, desiredMCP, desiredOrder, certainMCP)
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", configPath, err)
			}
		}

		action := actionUnchanged
		if !existsTOML && afterTOML != "" {
			action = actionCreate
		} else if afterTOML != beforeTOML {
			action = actionUpdate
		}

		fp := FilePlan{
			Agent:            AgentCodex,
			Path:             configPath,
			ResolvedPath:     resolvedConfigPath,
			Action:           action,
			Before:           beforeTOML,
			After:            afterTOML,
			BeforeStamp:      beforeStamp,
			Mode:             modeTOML,
			Exists:           existsTOML,
			TracksOwnership:  true,
			CurrentOwnership: PathOwnership{MCP: certainMCP},
		}

		if len(remainingUnclearMCP) > 0 {
			fp.Action = actionUnchanged
			fp.After = beforeTOML
			fp.NextOwnership = fp.CurrentOwnership
			nextState = nextState.withPathOwnership(resolvedConfigPath, fp.CurrentOwnership)
			entries := make([]string, 0, len(remainingUnclearMCP))
			for _, name := range remainingUnclearMCP {
				entries = append(entries, fmt.Sprintf("mcp server %q", name))
			}
			plan.UnclearMessages = append(plan.UnclearMessages, formatUnclearMessage(AgentCodex, configPath, entries))
		} else {
			own := PathOwnership{MCP: ownedMCP}
			fp.NextOwnership = own
			nextState = nextState.withPathOwnership(resolvedConfigPath, own)
		}
		plan.Files = append(plan.Files, fp)
	} else {
		nextState = nextState.forgetPath(resolvedConfigPath)
	}

	rulesPath := filepath.Join(configDir, "rules", "devex.rules")
	beforeRules, existsRules, modeRules, err := readExistingFile(rulesPath, settingsFileMode)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	if existsRules && !strings.HasPrefix(beforeRules, codexRulesHeader) {
		return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s was not written by DevEx (missing %q header); rename it so DevEx can manage this file", rulesPath, strings.TrimSpace(codexRulesHeader))
	}
	hasRules := len(spec.AllowedCommands) > 0 || len(spec.DeniedCommands) > 0
	switch {
	case hasRules:
		afterRules, err := renderCodexRules(spec.AllowedCommands, spec.DeniedCommands)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
		action := actionUnchanged
		if !existsRules {
			action = actionCreate
		} else if afterRules != beforeRules {
			action = actionUpdate
		}
		plan.Files = append(plan.Files, FilePlan{
			Agent:  AgentCodex,
			Path:   rulesPath,
			Action: action,
			Before: beforeRules,
			After:  afterRules,
			Mode:   modeRules,
			Exists: existsRules,
		})
	case existsRules:
		plan.Files = append(plan.Files, FilePlan{
			Agent:  AgentCodex,
			Path:   rulesPath,
			Action: actionDelete,
			Before: beforeRules,
			After:  "",
			Mode:   modeRules,
			Exists: true,
		})
	}

	plan.MCPConfigPath = resolvedConfigPath
	return plan, nextState, nil
}

func planGemini(spec AgentSpec, configDir string, prev AgentManagedState) (AgentPlan, AgentManagedState, error) {
	var plan AgentPlan
	nextState := prev.clone()

	if fp, err := planInstructionsFile(AgentGemini, filepath.Join(configDir, "GEMINI.md"), spec.Instructions); err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	} else if fp != nil {
		plan.Files = append(plan.Files, *fp)
	}

	desiredAllow := make([]string, 0, len(spec.AllowedCommands))
	for _, cmd := range spec.AllowedCommands {
		desiredAllow = append(desiredAllow, formatGeminiShellRule(cmd))
	}
	desiredDeny := make([]string, 0, len(spec.DeniedCommands))
	for _, cmd := range spec.DeniedCommands {
		desiredDeny = append(desiredDeny, formatGeminiShellRule(cmd))
	}

	settingsPath := filepath.Join(configDir, "settings.json")
	resolvedSettingsPath, err := resolveCanonicalWriteTarget(settingsPath)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	before, exists, mode, beforeStamp, err := readExistingFileWithStamp(settingsPath, settingsFileMode)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}

	committedOwn, pendingOwn, unsure := reconcilePathStamp(prev, resolvedSettingsPath, beforeStamp)
	prevPerms := committedOwn.Permissions
	prevMCP := committedOwn.MCP
	prevContainerCreated := committedOwn.MCPContainerCreated
	if unsure {
		prevContainerCreated = committedOwn.MCPContainerCreated && pendingOwn.MCPContainerCreated
	}

	hasSettingsWork := spec.Model != "" || spec.Preset != "" ||
		len(desiredAllow) > 0 || len(desiredDeny) > 0 ||
		len(prevPerms.Allow) > 0 || len(prevPerms.Deny) > 0 ||
		len(spec.MCPServers) > 0 || len(prevMCP) > 0 ||
		(unsure && (!pendingOwn.Permissions.isEmpty() || len(pendingOwn.MCP) > 0))

	if !exists && !hasSettingsWork {
		return plan, nextState.forgetPath(resolvedSettingsPath), nil
	}

	var doc *jsonObject
	if exists {
		doc, err = ParseJSONObject([]byte(before), settingsPath)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
	} else {
		doc = &jsonObject{}
	}
	origDoc := doc.Clone()
	if prev.hasPathState(resolvedSettingsPath) {
		if err := hiddenSectionError(settingsPath, doc.DuplicateKeys, "/tools", "/tools/allowed", "/tools/exclude", "/mcpServers"); err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
	}

	var existingAllow, existingDeny []string
	if rawTools, ok := doc.Get("tools"); ok {
		if toolsObj, isObj := rawTools.(*jsonObject); isObj {
			if len(desiredAllow) > 0 || len(prevPerms.Allow) > 0 || len(pendingOwn.Permissions.Allow) > 0 {
				existingAllow, _, err = toolsObj.GetStringArray("allowed")
				if err != nil {
					return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: tools.%w", settingsPath, err)
				}
			}
			if len(desiredDeny) > 0 || len(prevPerms.Deny) > 0 || len(pendingOwn.Permissions.Deny) > 0 {
				existingDeny, _, err = toolsObj.GetStringArray("exclude")
				if err != nil {
					return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: tools.%w", settingsPath, err)
				}
			}
		}
	}
	presentMCP := func(name string) bool {
		raw, ok := doc.Get("mcpServers")
		if !ok {
			return false
		}
		obj, isObj := raw.(*jsonObject)
		if !isObj {
			return false
		}
		_, present := obj.Get(name)
		return present
	}

	certainAllow, unclearAllow := reconcileStringList(prevPerms.Allow, pendingOwn.Permissions.Allow, existingAllow, unsure)
	certainDeny, unclearDeny := reconcileStringList(prevPerms.Deny, pendingOwn.Permissions.Deny, existingDeny, unsure)
	certainMCP, unclearMCP := reconcileMCPNames(prevMCP, pendingOwn.MCP, presentMCP, unsure)

	desiredMCPNames := make(map[string]bool, len(spec.MCPServers))
	for _, srv := range spec.MCPServers {
		desiredMCPNames[srv.Name] = true
	}
	var remainingUnclearMCP []string
	for _, name := range unclearMCP {
		if !desiredMCPNames[name] {
			remainingUnclearMCP = append(remainingUnclearMCP, name)
		}
	}

	if spec.Model != "" {
		modelObj, err := doc.EnsureObject("model")
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", settingsPath, err)
		}
		modelObj.Set("name", newJSONString(spec.Model))
	}

	if spec.Preset != "" {
		approvalMode, err := geminiPresetMode(spec.Preset)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
		generalObj, err := doc.EnsureObject("general")
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", settingsPath, err)
		}
		generalObj.Set("defaultApprovalMode", newJSONString(approvalMode))
	}

	var ownedAllow, ownedDeny []string
	if len(desiredAllow) > 0 || len(desiredDeny) > 0 || len(certainAllow) > 0 || len(certainDeny) > 0 {
		toolsObj, err := doc.EnsureObject("tools")
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: %w", settingsPath, err)
		}
		if len(desiredAllow) > 0 || len(certainAllow) > 0 {
			existingAllow, _, err := toolsObj.GetStringArray("allowed")
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: tools.%w", settingsPath, err)
			}
			ownedAllow = OwnedEntries(existingAllow, certainAllow, desiredAllow)
			merged := MergeStringList(existingAllow, certainAllow, desiredAllow)
			toolsObj.SetStringArray("allowed", merged)
		}
		if len(desiredDeny) > 0 || len(certainDeny) > 0 {
			existingDeny, _, err := toolsObj.GetStringArray("exclude")
			if err != nil {
				return AgentPlan{}, AgentManagedState{}, fmt.Errorf("%s: tools.%w", settingsPath, err)
			}
			ownedDeny = OwnedEntries(existingDeny, certainDeny, desiredDeny)
			merged := MergeStringList(existingDeny, certainDeny, desiredDeny)
			toolsObj.SetStringArray("exclude", merged)
		}
	}

	ownedMCP, containerCreated, mcpWarnings, err := mergeJSONMCPServers(
		AgentGemini,
		settingsPath,
		"mcpServers",
		doc,
		spec.MCPServers,
		certainMCP,
		prevContainerCreated,
		renderGeminiMCPServerObject,
		nativeRefMatcher(AgentGemini),
	)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	plan.Warnings = append(plan.Warnings, mcpWarnings...)
	plan.MCPConfigPath = resolvedSettingsPath

	fp := buildJSONFilePlan(AgentGemini, settingsPath, before, exists, mode, origDoc, doc)
	fp.ResolvedPath = resolvedSettingsPath
	fp.BeforeStamp = beforeStamp
	fp.TracksOwnership = true
	fp.CurrentOwnership = PathOwnership{
		Permissions:         PermissionOwnership{Allow: certainAllow, Deny: certainDeny},
		MCP:                 certainMCP,
		MCPContainerCreated: prevContainerCreated && len(certainMCP) > 0,
	}

	if len(unclearAllow) > 0 || len(unclearDeny) > 0 || len(remainingUnclearMCP) > 0 {
		allDesired := len(remainingUnclearMCP) == 0 &&
			allInSlice(unclearAllow, desiredAllow) &&
			allInSlice(unclearDeny, desiredDeny)
		if allDesired && fp.Action == actionUnchanged {
			fp.KeepStateAsIs = true
		} else {
			fp.Action = actionUnchanged
			fp.After = before
			fp.NextOwnership = fp.CurrentOwnership
			nextState = nextState.withPathOwnership(resolvedSettingsPath, fp.CurrentOwnership)
			var entries []string
			for _, e := range unclearAllow {
				entries = append(entries, fmt.Sprintf("tools.allowed %q", e))
			}
			for _, e := range unclearDeny {
				entries = append(entries, fmt.Sprintf("tools.exclude %q", e))
			}
			for _, name := range remainingUnclearMCP {
				entries = append(entries, fmt.Sprintf("mcp server %q", name))
			}
			plan.UnclearMessages = append(plan.UnclearMessages, formatUnclearMessage(AgentGemini, settingsPath, entries))
		}
	} else {
		if fp.Action != actionUnchanged && len(origDoc.DuplicateKeys) > 0 {
			return AgentPlan{}, AgentManagedState{}, duplicateKeyError(settingsPath, origDoc.DuplicateKeys[0])
		}
		own := PathOwnership{
			Permissions: PermissionOwnership{
				Allow: ownedAllow,
				Deny:  ownedDeny,
			},
			MCP:                 ownedMCP,
			MCPContainerCreated: containerCreated,
		}
		fp.NextOwnership = own
		nextState = nextState.withPathOwnership(resolvedSettingsPath, own)
	}
	plan.Files = append(plan.Files, fp)
	return plan, nextState, nil
}

func planOpenCode(spec AgentSpec, configDir string, prev AgentManagedState) (AgentPlan, AgentManagedState, error) {
	var plan AgentPlan
	nextState := prev.clone()

	if fp, err := planInstructionsFile(AgentOpenCode, filepath.Join(configDir, "AGENTS.md"), spec.Instructions); err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	} else if fp != nil {
		plan.Files = append(plan.Files, *fp)
	}

	// OpenCode reads both opencode.json and opencode.jsonc, with opencode.jsonc
	// taking precedence when present. Target opencode.jsonc if it already exists
	// (editing it in place so comments and trailing commas survive), otherwise
	// manage opencode.json.
	jsonPath := filepath.Join(configDir, "opencode.json")
	jsoncPath := filepath.Join(configDir, "opencode.jsonc")
	resolvedJSONPath, err := resolveCanonicalWriteTarget(jsonPath)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	resolvedJSONCPath, err := resolveCanonicalWriteTarget(jsoncPath)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}

	_, jsoncLstatErr := os.Lstat(jsoncPath)
	jsoncSelected := jsoncLstatErr == nil
	settingsPath := jsonPath
	resolvedSettingsPath := resolvedJSONPath
	otherPath := ""
	resolvedOtherPath := ""
	if jsoncSelected {
		settingsPath = jsoncPath
		resolvedSettingsPath = resolvedJSONCPath
		if resolvedJSONPath != resolvedJSONCPath {
			if _, statErr := os.Stat(jsonPath); errors.Is(statErr, os.ErrNotExist) {
				plan.ForgetPaths = append(plan.ForgetPaths, resolvedJSONPath)
			} else {
				otherPath = jsonPath
				resolvedOtherPath = resolvedJSONPath
			}
		}
	} else if resolvedJSONPath != resolvedJSONCPath {
		plan.ForgetPaths = append(plan.ForgetPaths, resolvedJSONCPath)
	}
	for _, path := range plan.ForgetPaths {
		nextState = nextState.forgetPath(path)
	}

	var ownedInOtherMCP []string
	if otherPath != "" && prev.hasPathState(resolvedOtherPath) {
		ownedInOtherMCP, err = reconcileOpenCodeOtherMCP(otherPath, resolvedOtherPath, prev)
		if err != nil {
			return AgentPlan{}, AgentManagedState{}, err
		}
	}

	fp, nextOwn, keepAsIs, unclearMsg, warnings, err := planOpenCodeFile(
		settingsPath,
		resolvedSettingsPath,
		otherPath,
		ownedInOtherMCP,
		spec,
		prev,
	)
	if err != nil {
		return AgentPlan{}, AgentManagedState{}, err
	}
	plan.Warnings = append(plan.Warnings, warnings...)
	plan.MCPConfigPath = resolvedSettingsPath
	if unclearMsg != "" {
		plan.UnclearMessages = append(plan.UnclearMessages, unclearMsg)
	}
	if fp != nil {
		plan.Files = append(plan.Files, *fp)
		if !keepAsIs {
			nextState = nextState.withPathOwnership(resolvedSettingsPath, nextOwn)
		}
	} else if !keepAsIs {
		nextState = nextState.forgetPath(resolvedSettingsPath)
	}

	// When opencode.jsonc is the target and DevEx owns anything in opencode.json
	// (committed or pending), also plan opencode.json with an empty spec AFTER
	// the target file to remove DevEx's entries there. Wait until the target
	// holds them: if it was left alone, a denied command would become allowed.
	if otherPath != "" && unclearMsg == "" && prev.hasPathState(resolvedOtherPath) {
		otherFP, otherNextOwn, otherKeepAsIs, otherUnclear, otherWarnings, otherErr := planOpenCodeFile(
			otherPath,
			resolvedOtherPath,
			"",
			nil,
			AgentSpec{Name: AgentOpenCode},
			prev,
		)
		if otherErr != nil {
			return AgentPlan{}, AgentManagedState{}, otherErr
		}
		plan.Warnings = append(plan.Warnings, otherWarnings...)
		if otherUnclear != "" {
			plan.UnclearMessages = append(plan.UnclearMessages, otherUnclear)
		}
		if otherFP != nil {
			plan.Files = append(plan.Files, *otherFP)
			if !otherKeepAsIs {
				nextState = nextState.withPathOwnership(resolvedOtherPath, otherNextOwn)
			}
		} else if !otherKeepAsIs {
			nextState = nextState.forgetPath(resolvedOtherPath)
		}
	}

	return plan, nextState, nil
}

func reconcileOpenCodeOtherMCP(otherPath, resolvedOtherPath string, prev AgentManagedState) ([]string, error) {
	_, exists, _, stamp, err := readExistingFileWithStamp(otherPath, settingsFileMode)
	if err != nil || !exists {
		return nil, err
	}
	committed, pending, unsure := reconcilePathStamp(prev, resolvedOtherPath, stamp)
	if !unsure {
		return committed.MCP, nil
	}
	certain, _ := reconcileMCPNames(committed.MCP, pending.MCP, nil, true)
	return certain, nil
}

func planOpenCodeFile(
	settingsPath, resolvedSettingsPath, otherPath string,
	ownedInOtherMCP []string,
	spec AgentSpec,
	prev AgentManagedState,
) (fp *FilePlan, nextOwn PathOwnership, keepStateAsIs bool, unclearMsg string, warnings []string, err error) {
	presetRules, err := openCodePresetRules(spec.Preset)
	if err != nil {
		return nil, PathOwnership{}, false, "", nil, err
	}
	allowRules := make([]OpenCodeRule, 0, len(spec.AllowedCommands))
	for _, cmd := range spec.AllowedCommands {
		allowRules = append(allowRules, OpenCodeRule{
			Action:   "shell",
			Resource: formatOpenCodeShellResource(cmd),
			Effect:   "allow",
		})
	}
	denyRules := make([]OpenCodeRule, 0, len(spec.DeniedCommands))
	for _, cmd := range spec.DeniedCommands {
		denyRules = append(denyRules, OpenCodeRule{
			Action:   "shell",
			Resource: formatOpenCodeShellResource(cmd),
			Effect:   "deny",
		})
	}
	explicitRules := uniqueOpenCodeRules(append(allowRules, denyRules...))
	desiredRules := uniqueOpenCodeRules(slices.Concat(presetRules, explicitRules))

	before, exists, mode, beforeStamp, err := readExistingFileWithStamp(settingsPath, settingsFileMode)
	if err != nil {
		return nil, PathOwnership{}, false, "", nil, err
	}

	committedOwn, pendingOwn, unsure := reconcilePathStamp(prev, resolvedSettingsPath, beforeStamp)
	prevPerms := committedOwn.Permissions
	prevMCP := committedOwn.MCP
	prevContainerCreated := committedOwn.MCPContainerCreated
	if unsure {
		prevContainerCreated = committedOwn.MCPContainerCreated && pendingOwn.MCPContainerCreated
	}

	hasSettingsWork := spec.Model != "" ||
		len(desiredRules) > 0 || len(prevPerms.Permissions) > 0 || len(prevPerms.PresetPermissions) > 0 ||
		len(spec.MCPServers) > 0 || len(prevMCP) > 0 ||
		(unsure && (!pendingOwn.Permissions.isEmpty() || len(pendingOwn.MCP) > 0))
	if !exists && !hasSettingsWork {
		return nil, PathOwnership{}, false, "", nil, nil
	}

	var doc *jsonObject
	var jsoncAST *hujson.Value
	switch {
	case exists && isJSONCPath(settingsPath):
		ast, parsed, parseErr := parseJSONCObject([]byte(before), settingsPath)
		if parseErr != nil {
			return nil, PathOwnership{}, false, "", nil, parseErr
		}
		doc = parsed
		if !ast.IsStandard() {
			jsoncAST = &ast
		}
	case exists:
		doc, err = ParseJSONObject([]byte(before), settingsPath)
		if err != nil {
			return nil, PathOwnership{}, false, "", nil, err
		}
	default:
		doc = &jsonObject{}
	}
	origDoc := doc.Clone()
	if prev.hasPathState(resolvedSettingsPath) {
		if err := hiddenSectionError(settingsPath, doc.DuplicateKeys, "/permissions", "/mcp", "/mcp/servers"); err != nil {
			return nil, PathOwnership{}, false, "", nil, err
		}
	}

	var existingItems []jsonValue
	if rawPerms, ok := doc.Get("permissions"); ok {
		if len(desiredRules) > 0 || !prevPerms.isEmpty() || !pendingOwn.Permissions.isEmpty() {
			arr, isArr := rawPerms.(*jsonArray)
			if !isArr {
				return nil, PathOwnership{}, false, "", nil, fmt.Errorf("%s: key \"permissions\" must be a JSON array", settingsPath)
			}
			existingItems = arr.Items
		}
	}

	commented := jsoncPermissionsCommented(jsoncAST)
	certainPreset, certainExplicit, unclearRules := reconcileOpenCodePermissions(existingItems, commented, prevPerms, pendingOwn.Permissions, unsure)

	presentMCP := func(name string) bool {
		raw, ok := doc.Get("mcp")
		if !ok {
			return false
		}
		mcpObj, isObj := raw.(*jsonObject)
		if !isObj {
			return false
		}
		if v2, isV2 := openCodeV2ServersContainer(mcpObj); isV2 {
			_, present := v2.Get(name)
			return present
		}
		_, present := mcpObj.Get(name)
		return present
	}
	certainMCP, unclearMCP := reconcileMCPNames(prevMCP, pendingOwn.MCP, presentMCP, unsure)

	desiredMCPNames := make(map[string]bool, len(spec.MCPServers))
	for _, srv := range spec.MCPServers {
		desiredMCPNames[srv.Name] = true
	}
	var remainingUnclearMCP []string
	for _, name := range unclearMCP {
		if !desiredMCPNames[name] {
			remainingUnclearMCP = append(remainingUnclearMCP, name)
		}
	}

	if spec.Model != "" {
		doc.Set("model", newJSONString(spec.Model))
	}

	stripIndices := make(map[int]bool, len(certainPreset)+len(certainExplicit))
	for _, loc := range certainPreset {
		stripIndices[loc.Index] = true
	}
	for _, loc := range certainExplicit {
		stripIndices[loc.Index] = true
	}

	var (
		ownedPerms PermissionOwnership
		arrayKept  map[string][]int
	)
	if len(desiredRules) > 0 || len(stripIndices) > 0 {
		explicitToAdd := explicitRules
		if len(unclearRules) > 0 && len(remainingUnclearMCP) == 0 && allOpenCodeRulesIn(unclearRules, desiredRules) {
			// When checking whether an all-desired unclear plan would leave
			// the file unchanged, don't append duplicates of explicit rules
			// that already sit at the tail of the kept items.
			keptTail := make([]jsonValue, 0, len(existingItems))
			for i, item := range existingItems {
				if !stripIndices[i] {
					keptTail = append(keptTail, item)
				}
			}
			if openCodeItemsEndWith(keptTail, explicitRules) {
				explicitToAdd = nil
			}
		}
		var merged []jsonValue
		var keptOrigIdx []int
		merged, keptOrigIdx, ownedPerms = mergeOpenCodePermissions(existingItems, stripIndices, presetRules, explicitToAdd)
		// DevEx never writes comments, so the user may have replaced a commented
		// rule. It can stay where it is, but DevEx must not delete it.
		userMayOwn := func(loc locatedOpenCodeRule) bool {
			return loc.Index < len(commented) && commented[loc.Index] && !slices.Contains(keptOrigIdx, loc.Index)
		}
		for _, loc := range slices.Concat(certainPreset, certainExplicit) {
			if userMayOwn(loc) {
				unclearRules = append(unclearRules, loc.Rule)
			}
		}
		certainPreset = slices.DeleteFunc(certainPreset, userMayOwn)
		certainExplicit = slices.DeleteFunc(certainExplicit, userMayOwn)
		doc.Set("permissions", &jsonArray{Items: merged})
		arrayKept = map[string][]int{"/permissions": keptOrigIdx}
	}

	ownedMCP, containerCreated, mcpWarnings, err := mergeOpenCodeMCPServers(
		settingsPath,
		otherPath,
		ownedInOtherMCP,
		doc,
		spec.MCPServers,
		certainMCP,
		prevContainerCreated,
	)
	if err != nil {
		return nil, PathOwnership{}, false, "", nil, err
	}
	warnings = append(warnings, mcpWarnings...)

	built := buildJSONFilePlan(AgentOpenCode, settingsPath, before, exists, mode, origDoc, doc)
	built.ResolvedPath = resolvedSettingsPath
	built.BeforeStamp = beforeStamp
	built.TracksOwnership = true
	built.CurrentOwnership = committedOwn
	if unsure || len(unclearRules) > 0 {
		built.CurrentOwnership = PathOwnership{
			Permissions:         openCodeOwnership(existingItems, certainPreset, certainExplicit),
			MCP:                 certainMCP,
			MCPContainerCreated: prevContainerCreated && len(certainMCP) > 0,
		}
	}

	if len(unclearRules) > 0 || len(remainingUnclearMCP) > 0 {
		allDesired := len(remainingUnclearMCP) == 0 && allOpenCodeRulesIn(unclearRules, desiredRules)
		if allDesired && built.Action == actionUnchanged {
			built.KeepStateAsIs = true
			return &built, PathOwnership{}, true, "", warnings, nil
		}
		built.Action = actionUnchanged
		built.After = before
		built.NextOwnership = built.CurrentOwnership
		var entries []string
		for _, r := range unclearRules {
			entries = append(entries, formatOpenCodeRuleEntry(r))
		}
		for _, name := range remainingUnclearMCP {
			entries = append(entries, fmt.Sprintf("mcp server %q", name))
		}
		return &built, built.NextOwnership, false, formatUnclearMessage(AgentOpenCode, settingsPath, entries), warnings, nil
	}

	// Always ask the patch: moving DevEx's rule past an equal, commented user
	// rule leaves the values equal but still changes the file.
	if jsoncAST != nil {
		after, patchErr := patchJSONC(*jsoncAST, settingsPath, before, origDoc, doc, arrayKept)
		if patchErr != nil {
			return nil, PathOwnership{}, false, "", warnings, patchErr
		}
		built.After = after
		built.Action = actionUpdate
		if after == before {
			built.Action = actionUnchanged
		}
	} else if built.Action != actionUnchanged && len(origDoc.DuplicateKeys) > 0 {
		return nil, PathOwnership{}, false, "", warnings, duplicateKeyError(settingsPath, origDoc.DuplicateKeys[0])
	}

	own := PathOwnership{
		Permissions:         ownedPerms,
		MCP:                 ownedMCP,
		MCPContainerCreated: containerCreated,
	}
	built.NextOwnership = own
	return &built, own, false, "", warnings, nil
}

func allInSlice(needles, haystack []string) bool {
	for _, n := range needles {
		if !slices.Contains(haystack, n) {
			return false
		}
	}
	return true
}

func allOpenCodeRulesIn(needles, haystack []OpenCodeRule) bool {
	for _, n := range needles {
		if !slices.Contains(haystack, n) {
			return false
		}
	}
	return true
}

func openCodeItemsEndWith(items []jsonValue, suffix []OpenCodeRule) bool {
	if len(suffix) == 0 {
		return true
	}
	if len(items) < len(suffix) {
		return false
	}
	start := len(items) - len(suffix)
	for i, r := range suffix {
		parsed, ok := exactOpenCodeRule(items[start+i])
		if !ok || parsed != r {
			return false
		}
	}
	return true
}

// openCodeOwnership records the preset and explicit rules DevEx owns in items
// and where each one sits.
func openCodeOwnership(items []jsonValue, preset, explicit []locatedOpenCodeRule) PermissionOwnership {
	if len(preset) == 0 && len(explicit) == 0 {
		return PermissionOwnership{}
	}
	own := PermissionOwnership{Layout: openCodeLayout(items)}
	for _, loc := range preset {
		own.PresetPermissions = append(own.PresetPermissions, loc.Rule)
		own.LayoutIndex = append(own.LayoutIndex, loc.Index)
	}
	for _, loc := range explicit {
		own.Permissions = append(own.Permissions, loc.Rule)
		own.LayoutIndex = append(own.LayoutIndex, loc.Index)
	}
	return own
}

func buildJSONFilePlan(agent, path, before string, exists bool, mode os.FileMode, origDoc, doc *jsonObject) FilePlan {
	if exists && origDoc.jsonEqual(doc) {
		return FilePlan{
			Agent:  agent,
			Path:   path,
			Action: actionUnchanged,
			Before: before,
			After:  before,
			Mode:   mode,
			Exists: true,
		}
	}
	after := doc.MarshalIndent()
	action := actionCreate
	if exists {
		if after == before {
			action = actionUnchanged
		} else {
			action = actionUpdate
		}
	}
	return FilePlan{
		Agent:  agent,
		Path:   path,
		Action: action,
		Before: before,
		After:  after,
		Mode:   mode,
		Exists: exists,
	}
}

func claudePresetMode(preset string) (string, error) {
	switch preset {
	case PresetStrict:
		return "default", nil
	case PresetBalanced:
		return "acceptEdits", nil
	default:
		return "", fmt.Errorf("unsupported preset %q", preset)
	}
}

func codexPresetModes(preset string) (approvalPolicy, sandboxMode string, err error) {
	switch preset {
	case PresetStrict:
		return "on-request", "read-only", nil
	case PresetBalanced:
		return "on-request", "workspace-write", nil
	default:
		return "", "", fmt.Errorf("unsupported preset %q", preset)
	}
}

func geminiPresetMode(preset string) (string, error) {
	switch preset {
	case PresetStrict:
		return "default", nil
	case PresetBalanced:
		return "auto_edit", nil
	default:
		return "", fmt.Errorf("unsupported preset %q", preset)
	}
}

func openCodePresetRules(preset string) ([]OpenCodeRule, error) {
	switch preset {
	case "":
		return nil, nil
	case PresetStrict:
		return []OpenCodeRule{
			{Action: "edit", Resource: "*", Effect: "ask"},
			{Action: "shell", Resource: "*", Effect: "ask"},
		}, nil
	case PresetBalanced:
		return []OpenCodeRule{
			{Action: "edit", Resource: "*", Effect: "allow"},
			{Action: "shell", Resource: "*", Effect: "ask"},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported preset %q", preset)
	}
}

func formatClaudeBashRule(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.Contains(cmd, "*") {
		return fmt.Sprintf("Bash(%s)", cmd)
	}
	return fmt.Sprintf("Bash(%s *)", cmd)
}

func formatGeminiShellRule(cmd string) string {
	return fmt.Sprintf("run_shell_command(%s)", strings.TrimSpace(cmd))
}

func formatOpenCodeShellResource(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.Contains(cmd, "*") {
		return cmd
	}
	return cmd + " *"
}

func openCodeRuleFromJSON(v jsonValue) (OpenCodeRule, bool) {
	obj, ok := v.(*jsonObject)
	if !ok {
		return OpenCodeRule{}, false
	}
	actVal, ok1 := obj.Get("action")
	resVal, ok2 := obj.Get("resource")
	effVal, ok3 := obj.Get("effect")
	if !ok1 || !ok2 || !ok3 {
		return OpenCodeRule{}, false
	}
	actRaw, ok1 := actVal.(jsonRaw)
	resRaw, ok2 := resVal.(jsonRaw)
	effRaw, ok3 := effVal.(jsonRaw)
	if !ok1 || !ok2 || !ok3 {
		return OpenCodeRule{}, false
	}
	act, ok1 := actRaw.asString()
	res, ok2 := resRaw.asString()
	eff, ok3 := effRaw.asString()
	if !ok1 || !ok2 || !ok3 {
		return OpenCodeRule{}, false
	}
	return OpenCodeRule{Action: act, Resource: res, Effect: eff}, true
}

func openCodeRuleToJSON(r OpenCodeRule) *jsonObject {
	return &jsonObject{
		Entries: []jsonEntry{
			{Key: "action", Value: newJSONString(r.Action)},
			{Key: "resource", Value: newJSONString(r.Resource)},
			{Key: "effect", Value: newJSONString(r.Effect)},
		},
	}
}

// mergeOpenCodePermissions keeps every non-DevEx rule object verbatim and in
// order, because OpenCode V2 uses the last matching rule. It strips only the
// exact indices located for DevEx's certain owned rules, and returns the
// merged items along with the original index in existing of each kept item
// (-1 for newly inserted DevEx rules).
func mergeOpenCodePermissions(
	existing []jsonValue,
	stripIndices map[int]bool,
	presetRules, explicitRules []OpenCodeRule,
) (merged []jsonValue, keptOrigIdx []int, owned PermissionOwnership) {
	var ownedPreset []locatedOpenCodeRule
	keptItems := make([]jsonValue, 0, len(existing))
	keptFrom := make([]int, 0, len(existing))
	for i, item := range existing {
		if stripIndices[i] {
			continue
		}
		keptItems = append(keptItems, item)
		keptFrom = append(keptFrom, i)
	}

	userRules := make([]OpenCodeRule, 0, len(keptItems))
	for _, item := range keptItems {
		if parsed, ok := openCodeRuleFromJSON(item); ok {
			userRules = append(userRules, parsed)
		}
	}
	for _, r := range uniqueOpenCodeRules(presetRules) {
		if !slices.Contains(userRules, r) {
			ownedPreset = append(ownedPreset, locatedOpenCodeRule{Rule: r, Index: len(merged)})
			merged = append(merged, openCodeRuleToJSON(r))
			keptOrigIdx = append(keptOrigIdx, -1)
		}
	}
	merged = append(merged, keptItems...)
	keptOrigIdx = append(keptOrigIdx, keptFrom...)
	explicit := uniqueOpenCodeRules(explicitRules)
	ownedExplicit := make([]locatedOpenCodeRule, 0, len(explicit))
	for _, r := range explicit {
		ownedExplicit = append(ownedExplicit, locatedOpenCodeRule{Rule: r, Index: len(merged)})
		merged = append(merged, openCodeRuleToJSON(r))
		keptOrigIdx = append(keptOrigIdx, -1)
	}
	return merged, keepUnmovedRules(existing, merged, keptOrigIdx, stripIndices), openCodeOwnership(merged, ownedPreset, ownedExplicit)
}

// keepUnmovedRules maps each DevEx rule that comes back at the index it was
// taken from to its old element, so an unchanged rule is not rewritten.
func keepUnmovedRules(existing, merged []jsonValue, keptOrigIdx []int, stripIndices map[int]bool) []int {
	out := slices.Clone(keptOrigIdx)
	last := -1
	for k, origIdx := range out {
		if origIdx < 0 {
			if !stripIndices[k] || !jsonSemanticEqual(existing[k], merged[k]) {
				continue
			}
			out[k], origIdx = k, k
		}
		if origIdx <= last {
			return keptOrigIdx
		}
		last = origIdx
	}
	return out
}

// exactOpenCodeRule matches only rule objects with exactly the three keys
// DevEx writes, so a user rule carrying extra keys is never taken for DevEx's.
func exactOpenCodeRule(v jsonValue) (OpenCodeRule, bool) {
	if obj, ok := v.(*jsonObject); !ok || len(obj.Entries) != 3 {
		return OpenCodeRule{}, false
	}
	return openCodeRuleFromJSON(v)
}

func renderCodexRules(allowed, denied []string) (string, error) {
	var b strings.Builder
	b.WriteString(codexRulesHeader)

	writeRule := func(cmd, decision, justification string) error {
		tokens, err := splitCommandTokens(cmd)
		if err != nil {
			return fmt.Errorf("parse command %q for Codex prefix_rule: %w", cmd, err)
		}
		b.WriteString("\nprefix_rule(\n")
		b.WriteString("    pattern = [")
		for i, tok := range tokens {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(tomlQuoteString(tok))
		}
		b.WriteString("],\n")
		fmt.Fprintf(&b, "    decision = %s,\n", tomlQuoteString(decision))
		fmt.Fprintf(&b, "    justification = %s,\n", tomlQuoteString(justification))
		b.WriteString(")\n")
		return nil
	}

	for _, cmd := range uniqueStrings(allowed) {
		if err := writeRule(cmd, "allow", "Allowed by DevEx agents configuration"); err != nil {
			return "", err
		}
	}
	for _, cmd := range uniqueStrings(denied) {
		if err := writeRule(cmd, "forbidden", "Denied by DevEx agents configuration"); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

func splitCommandTokens(cmd string) ([]string, error) {
	var (
		tokens   []string
		cur      strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
		hasToken bool
	)
	for _, r := range strings.TrimSpace(cmd) {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}
		if inDouble {
			switch r {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			default:
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}
		switch r {
		case '\\':
			escaped = true
			hasToken = true
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case ' ', '\t':
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if escaped || inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote or escape")
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	return tokens, nil
}

func uniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func uniqueOpenCodeRules(items []OpenCodeRule) []OpenCodeRule {
	if len(items) == 0 {
		return nil
	}
	out := make([]OpenCodeRule, 0, len(items))
	for _, r := range items {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}
