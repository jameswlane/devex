package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type miseListEntry struct {
	Version          string `json:"version"`
	RequestedVersion string `json:"requested_version"`
	InstallPath      string `json:"install_path"`
	Installed        bool   `json:"installed"`
	Active           bool   `json:"active"`
	Source           struct {
		Type string `json:"type"`
		Path string `json:"path"`
	} `json:"source"`
}

func (m *MisePlugin) itemGlobalConfig(item MiseItem, settings MiseSettings) bool {
	if item.Global != nil {
		return *item.Global
	}
	if settings.Global != nil {
		return *settings.Global
	}
	miseLocal := os.Getenv("MISE_LOCAL")
	if miseLocal == "" {
		return true
	}
	if miseLocal != "1" && miseLocal != "true" && miseLocal != "0" && miseLocal != "false" {
		m.logger.Warning("Invalid MISE_LOCAL value, using default --global")
		return true
	}
	return miseLocal != "1" && miseLocal != "true"
}

func (m *MisePlugin) runMise(ctx context.Context, settings MiseSettings, args ...string) error {
	env, err := miseEnv(settings)
	if err != nil {
		return err
	}
	if len(env) == 0 {
		return sdk.ExecCommandWithContext(ctx, false, "mise", args...)
	}
	cmd := sdk.NewCommandContext(ctx, "mise", args...)
	cmd.Env = mergeEnv(os.Environ(), env)
	if !sdk.IsUnattended(ctx) {
		cmd.Stdin = os.Stdin
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (m *MisePlugin) runMiseOutput(ctx context.Context, settings MiseSettings, args ...string) (string, error) {
	env, err := miseEnv(settings)
	if err != nil {
		return "", err
	}
	if len(env) == 0 {
		return sdk.ExecCommandOutputWithContext(ctx, "mise", args...)
	}
	cmd := sdk.NewCommandContext(ctx, "mise", args...)
	cmd.Env = mergeEnv(os.Environ(), env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if stderr.Len() > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return "", err
	}
	return stdout.String(), nil
}

type resolvedMiseItem struct {
	id          string
	global      bool
	allSpecs    []MiseToolSpec
	primary     []MiseToolSpec
	formatted   []string
	runtimeDeps []MiseRuntimeDep
}

func (m *MisePlugin) resolveItems(items []MiseItem, settings MiseSettings) ([]resolvedMiseItem, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no tools specified")
	}
	resolved := make([]resolvedMiseItem, 0, len(items))
	for _, item := range items {
		if err := validateRuntimeDeps(item.RuntimeDeps); err != nil {
			return nil, err
		}
		allSpecs, err := item.resolveTools()
		if err != nil {
			return nil, err
		}
		primary, err := item.primaryTools()
		if err != nil {
			return nil, err
		}
		formatted := make([]string, 0, len(allSpecs))
		for _, spec := range allSpecs {
			f, err := spec.Format()
			if err != nil {
				return nil, fmt.Errorf("invalid tool specification %q: %w", spec.Tool, err)
			}
			formatted = append(formatted, f)
		}
		resolved = append(resolved, resolvedMiseItem{
			id:          item.itemID(),
			global:      m.itemGlobalConfig(item, settings),
			allSpecs:    allSpecs,
			primary:     primary,
			formatted:   formatted,
			runtimeDeps: item.RuntimeDeps,
		})
	}
	return resolved, nil
}

type scopeSpecsGroup struct {
	global bool
	specs  []string
}

func groupFormattedByScope(items []resolvedMiseItem) []scopeSpecsGroup {
	var groups []scopeSpecsGroup
	index := make(map[bool]int)
	seen := make(map[bool]map[string]bool)
	for _, item := range items {
		idx, ok := index[item.global]
		if !ok {
			idx = len(groups)
			index[item.global] = idx
			seen[item.global] = make(map[string]bool)
			groups = append(groups, scopeSpecsGroup{global: item.global})
		}
		for _, spec := range item.formatted {
			if !seen[item.global][spec] {
				seen[item.global][spec] = true
				groups[idx].specs = append(groups[idx].specs, spec)
			}
		}
	}
	return groups
}

// handleInstall installs development tools using Mise in a single batched call per scope.
func (m *MisePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			var changes []sdk.Change
			missingDeps, _ := missingRuntimeDeps(ctx, item.runtimeDeps)
			for _, dep := range missingDeps {
				changes = append(changes, sdk.Change{
					Kind:   "package",
					Action: "install",
					Name:   dep.pkg,
				})
			}
			changes = append(changes, miseChanges(item.formatted, "install")...)
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: changes,
			})
		}
		return results, nil
	}

	// `devex install <app>` can run install directly without a prior ensure-installed
	// step, so install bootstraps mise itself on a fresh machine.
	if !m.IsAvailable() {
		if err := m.ensureInstalled(ctx, sdk.NewChanges(false), settings); err != nil {
			return nil, err
		}
		addUserBinToPath()
		if !m.IsAvailable() {
			return nil, fmt.Errorf("mise was installed but is not on PATH; open a new shell and retry")
		}
	}

	var allDeps []MiseRuntimeDep
	for _, item := range resolved {
		allDeps = append(allDeps, item.runtimeDeps...)
	}
	if err := m.ensureRuntimeDeps(ctx, allDeps); err != nil {
		return nil, err
	}

	writeTarget := resolveWriteTargetTools(settings)
	for _, group := range groupFormattedByScope(resolved) {
		useArgs := []string{"use"}
		if group.global {
			if writeTarget != "" {
				if dir := filepath.Dir(writeTarget); dir != "" && dir != "." {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						return nil, fmt.Errorf("create mise write_targets directory %s: %w", dir, err)
					}
				}
				useArgs = append(useArgs, "--path", writeTarget)
			} else {
				useArgs = append(useArgs, "--global")
			}
		}
		m.logger.Printf("Installing tools with Mise: %s\n", strings.Join(group.specs, ", "))
		if err := m.runMise(ctx, settings, append(useArgs, group.specs...)...); err != nil {
			return nil, fmt.Errorf("failed to install tools '%s': %w", strings.Join(group.specs, " "), err)
		}
		m.logger.Success("Installed tools: %s", strings.Join(group.specs, ", "))
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: miseChanges(item.formatted, "installed"),
		})
	}
	return results, nil
}

// handleUninstall removes primary development tools using Mise, honoring
// write_targets (explicit setting or user's global mise config, #616) while
// leaving local project pins untouched (#554).
func (m *MisePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	itemKeys := make([][]string, len(resolved))
	for i, item := range resolved {
		keys := make([]string, 0, len(item.primary))
		for _, spec := range item.primary {
			k, err := spec.ToolKey()
			if err != nil {
				return nil, err
			}
			keys = append(keys, k)
		}
		itemKeys[i] = keys
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for i, item := range resolved {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: miseChanges(itemKeys[i], "remove"),
			})
		}
		return results, nil
	}
	if slices.ContainsFunc(itemKeys, func(keys []string) bool { return len(keys) > 0 }) {
		if err := m.checkAvailable(); err != nil {
			return nil, err
		}
	}

	var globalKeys, localKeys []string
	seenGlobal := make(map[string]bool)
	seenLocal := make(map[string]bool)
	for i, item := range resolved {
		for _, k := range itemKeys[i] {
			if item.global {
				if !seenGlobal[k] {
					seenGlobal[k] = true
					globalKeys = append(globalKeys, k)
				}
			} else {
				if !seenLocal[k] {
					seenLocal[k] = true
					localKeys = append(localKeys, k)
				}
			}
		}
	}

	writeTarget := resolveWriteTargetTools(settings)
	if len(globalKeys) > 0 {
		if writeTarget != "" {
			if err := m.unuseWithArgs(ctx, settings, []string{"unuse", "--yes", "--path", writeTarget}, globalKeys); err != nil {
				return nil, err
			}
		} else {
			groups := m.groupGlobalRemovalPaths(ctx, settings, globalKeys)
			for _, g := range groups {
				args := []string{"unuse", "--yes"}
				if g.path != "" {
					args = append(args, "--path", g.path)
				} else {
					args = append(args, "--global")
				}
				if err := m.unuseWithArgs(ctx, settings, args, g.keys); err != nil {
					return nil, err
				}
			}
		}
	}

	if len(localKeys) > 0 {
		if err := m.unuseWithArgs(ctx, settings, []string{"unuse", "--yes"}, localKeys); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		status := sdk.StatusRemoved
		if len(itemKeys[i]) == 0 {
			status = sdk.StatusSkipped
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: miseChanges(itemKeys[i], "removed"),
		})
	}
	return results, nil
}

func (m *MisePlugin) unuseWithArgs(ctx context.Context, settings MiseSettings, baseArgs, keys []string) error {
	m.logger.Printf("Removing tools with Mise: %s\n", strings.Join(keys, ", "))
	if err := m.runMise(ctx, settings, append(baseArgs, keys...)...); err != nil {
		m.logger.Warning("Failed to remove tools %s: %v", strings.Join(keys, ", "), err)
		return err
	}
	m.logger.Success("Removed tools: %s", strings.Join(keys, ", "))
	return nil
}

type globalRemovalGroup struct {
	path string
	keys []string
}

// groupGlobalRemovalPaths queries `mise ls --global --json` so tools declared
// in a custom write_targets global config file (such as
// ~/.config/mise/conf.d/tools.toml, #616) are removed with `--path <file>`
// instead of `--global`, while local project pins are ignored (#554).
func (m *MisePlugin) groupGlobalRemovalPaths(ctx context.Context, settings MiseSettings, keys []string) []globalRemovalGroup {
	out, err := m.runMiseOutput(ctx, settings, "ls", "--global", "--json")
	if err != nil || strings.TrimSpace(out) == "" {
		return []globalRemovalGroup{{keys: keys}}
	}
	var listed map[string][]miseListEntry
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		return []globalRemovalGroup{{keys: keys}}
	}

	var groups []globalRemovalGroup
	groupIdx := make(map[string]int)
	addTo := func(path, key string) {
		idx, ok := groupIdx[path]
		if !ok {
			idx = len(groups)
			groupIdx[path] = idx
			groups = append(groups, globalRemovalGroup{path: path})
		}
		groups[idx].keys = append(groups[idx].keys, key)
	}

	for _, key := range keys {
		entries := lookupListedEntries(listed, key)
		var paths []string
		seenPath := make(map[string]bool)
		for _, entry := range entries {
			p := strings.TrimSpace(entry.Source.Path)
			if p != "" && !seenPath[p] {
				seenPath[p] = true
				paths = append(paths, p)
			}
		}
		if len(paths) == 0 {
			addTo("", key)
			continue
		}
		for _, p := range paths {
			addTo(p, key)
		}
	}
	return groups
}

// handleUpgrade upgrades Mise tools in a single mise upgrade call.
func (m *MisePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}

	if len(items) == 0 {
		if cc != nil && cc.Options.DryRun {
			return []sdk.Result{{Item: "mise", Status: sdk.StatusPlanned}}, nil
		}
		if err := m.checkAvailable(); err != nil {
			return nil, err
		}
		m.logger.Println("Updating Mise tools...")
		if err := m.runMise(ctx, settings, "upgrade"); err != nil {
			return nil, fmt.Errorf("failed to update tools: %w", err)
		}
		m.logger.Success("Mise tools updated successfully")
		return []sdk.Result{{Item: "mise", Status: sdk.StatusUpgraded}}, nil
	}

	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	var targets []string
	seen := make(map[string]bool)
	itemTargets := make([][]string, len(resolved))
	for i, item := range resolved {
		for _, spec := range item.primary {
			t, err := spec.UpgradeTarget()
			if err != nil {
				return nil, err
			}
			itemTargets[i] = append(itemTargets[i], t)
			if !seen[t] {
				seen[t] = true
				targets = append(targets, t)
			}
		}
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for i, item := range resolved {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: miseChanges(itemTargets[i], "upgrade"),
			})
		}
		return results, nil
	}
	// An item whose tools are all kept prerequisite runtimes has nothing of its
	// own to upgrade, and a bare `mise upgrade` would upgrade everything.
	if len(targets) > 0 {
		if err := m.checkAvailable(); err != nil {
			return nil, err
		}
		m.logger.Printf("Updating tools with Mise: %s\n", strings.Join(targets, ", "))
		if err := m.runMise(ctx, settings, append([]string{"upgrade"}, targets...)...); err != nil {
			return nil, fmt.Errorf("failed to update tools %s: %w", strings.Join(targets, ", "), err)
		}
		m.logger.Success("Updated tools: %s", strings.Join(targets, ", "))
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		status := sdk.StatusUpgraded
		if len(itemTargets[i]) == 0 {
			status = sdk.StatusSkipped
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: miseChanges(itemTargets[i], "upgraded"),
		})
	}
	return results, nil
}

// handleSearch searches for available tools.
func (m *MisePlugin) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			terms = append(terms, strings.TrimSpace(item.Query))
			continue
		}
		if len(item.Tools) > 0 {
			for _, spec := range item.Tools {
				if strings.TrimSpace(spec.Tool) != "" {
					terms = append(terms, strings.TrimSpace(spec.Tool))
				}
			}
			continue
		}
		if strings.TrimSpace(item.ID) != "" {
			terms = append(terms, strings.TrimSpace(item.ID))
		}
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}

	searchTerm := strings.Join(terms, " ")
	if err := m.ValidateCommandArg(searchTerm); err != nil {
		return nil, fmt.Errorf("invalid search term: %w", err)
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	m.logger.Printf("Searching for tools: %s\n", searchTerm)
	if err := m.runMise(ctx, settings, "plugins", "ls-remote", searchTerm); err != nil {
		return nil, fmt.Errorf("failed to search for tools: %w", err)
	}
	return []sdk.Result{{Item: searchTerm, Status: sdk.StatusInstalled}}, nil
}

// handleList lists installed tools in one mise call.
func (m *MisePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, _ []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	if err := m.checkAvailable(); err != nil {
		return nil, err
	}

	m.logger.Println("Listing installed tools...")
	var args []string
	switch {
	case settings.All:
		args = []string{"ls", "--all"}
	case settings.Current:
		args = []string{"current"}
	case settings.Outdated:
		args = []string{"outdated"}
	default:
		args = []string{"ls"}
	}
	if err := m.runMise(ctx, settings, args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "mise", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks whether each requested item's tools are installed in
// a single `mise ls --installed --json` call. When mise itself is not yet
// installed on the host, every item reports not_installed with exit 0.
func (m *MisePlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	if !m.IsAvailable() {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			results = append(results, sdk.Result{
				Item:   item.id,
				Status: sdk.StatusNotInstalled,
			})
		}
		return results, nil
	}

	installed, err := m.listInstalledTools(ctx, settings)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		allInstalled := true
		for _, spec := range item.allSpecs {
			if !specIsInstalled(installed, spec) {
				allInstalled = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.id,
			Status: status,
		})
	}
	return results, nil
}

func (m *MisePlugin) listInstalledTools(ctx context.Context, settings MiseSettings) (map[string][]miseListEntry, error) {
	output, err := m.runMiseOutput(ctx, settings, "ls", "--installed", "--json")
	if err != nil {
		return nil, fmt.Errorf("failed to list installed mise tools: %w", err)
	}
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return map[string][]miseListEntry{}, nil
	}
	var listed map[string][]miseListEntry
	if err := json.Unmarshal([]byte(trimmed), &listed); err != nil {
		return nil, fmt.Errorf("failed to parse mise ls --installed --json output: %w", err)
	}
	return listed, nil
}

func lookupListedEntries(listed map[string][]miseListEntry, key string) []miseListEntry {
	if entries, ok := listed[key]; ok {
		return entries
	}
	if key == "nodejs" {
		if entries, ok := listed["node"]; ok {
			return entries
		}
	}
	if key == "node" {
		if entries, ok := listed["nodejs"]; ok {
			return entries
		}
	}
	return nil
}

func specIsInstalled(listed map[string][]miseListEntry, spec MiseToolSpec) bool {
	key, err := spec.ToolKey()
	if err != nil {
		return false
	}
	entries := lookupListedEntries(listed, key)
	for _, entry := range entries {
		if !entry.Installed {
			continue
		}
		if versionMatches(spec.Version, entry) {
			return true
		}
	}
	return false
}

func versionMatches(want string, entry miseListEntry) bool {
	if want == "" || want == "latest" || want == "lts" {
		return true
	}
	if entry.RequestedVersion == want || entry.Version == want {
		return true
	}
	cleanWant := strings.TrimPrefix(want, "v")
	cleanHave := strings.TrimPrefix(entry.Version, "v")
	if cleanHave == cleanWant || strings.HasPrefix(cleanHave, cleanWant+".") {
		return true
	}
	return false
}

func miseChanges(tools []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(tools))
	for _, tool := range tools {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   tool,
		})
	}
	return changes
}
