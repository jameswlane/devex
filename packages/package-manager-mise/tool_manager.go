package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type miseListEntry struct {
	Version   string `json:"version"`
	Installed bool   `json:"installed"`
	Sources   []struct {
		Path             string `json:"path"`
		RequestedVersion string `json:"requested_version"`
	} `json:"sources"`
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

// runMise runs mise with the settings' environment plus extraEnv.
func (m *MisePlugin) runMise(ctx context.Context, settings MiseSettings, extraEnv []string, args ...string) error {
	env, err := miseEnv(settings)
	if err != nil {
		return err
	}
	env = append(env, extraEnv...)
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

// runMiseOutput runs mise with the settings' environment plus extraEnv and
// returns its stdout.
func (m *MisePlugin) runMiseOutput(ctx context.Context, settings MiseSettings, extraEnv []string, args ...string) (string, error) {
	env, err := miseEnv(settings)
	if err != nil {
		return "", err
	}
	env = append(env, extraEnv...)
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
	return groupByScope(items, func(i int) []string { return items[i].formatted })
}

// groupByScope groups each item's values (deduplicated) by the item's scope,
// in first-seen order.
func groupByScope(items []resolvedMiseItem, values func(int) []string) []scopeSpecsGroup {
	var groups []scopeSpecsGroup
	index := make(map[bool]int)
	seen := make(map[bool]map[string]bool)
	for i, item := range items {
		idx, ok := index[item.global]
		if !ok {
			idx = len(groups)
			index[item.global] = idx
			seen[item.global] = make(map[string]bool)
			groups = append(groups, scopeSpecsGroup{global: item.global})
		}
		for _, spec := range values(i) {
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

	// A refused project install must not follow a finished global one, so
	// resolve every scope before changing anything (#1134).
	groups := groupFormattedByScope(resolved)
	scopeArgs := make([][]string, len(groups))
	for i, group := range groups {
		if scopeArgs[i], err = m.useScopeArgs(ctx, settings, group.global); err != nil {
			return nil, err
		}
	}

	var allDeps []MiseRuntimeDep
	for _, item := range resolved {
		allDeps = append(allDeps, item.runtimeDeps...)
	}
	if err := m.ensureRuntimeDeps(ctx, allDeps, cc != nil && cc.Options.Offline); err != nil {
		return nil, err
	}

	for i, group := range groups {
		if group.global {
			if err := ensureWriteTargetDir(settings); err != nil {
				return nil, err
			}
		}
		useArgs := append([]string{"use"}, scopeArgs[i]...)
		m.logger.Printf("Installing tools with Mise: %s\n", strings.Join(group.specs, ", "))
		if err := m.runMise(ctx, settings, nil, append(useArgs, group.specs...)...); err != nil {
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

	// Find the project pins first, so a project mise can't read fails the
	// request before any global tool is removed (#1134).
	var localGroups []sourceGroup
	if len(localKeys) > 0 {
		listed, _, err := m.pinsInScope(ctx, settings, false)
		if err != nil {
			return nil, err
		}
		localGroups, _ = groupBySource(listed, localKeys)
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

	// A project item removes only pins in project config files. A tool with no
	// project pin is absent there: a bare `mise unuse` would fall back to the
	// global pin and prune the tool (#907).
	removedLocal := make(map[string]bool)
	for _, g := range localGroups {
		if err := m.unuseWithArgs(ctx, settings, []string{"unuse", "--yes", "--path", g.path}, g.keys); err != nil {
			return nil, err
		}
		for _, k := range g.keys {
			removedLocal[k] = true
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		removed := itemKeys[i]
		if !item.global {
			removed = slices.DeleteFunc(slices.Clone(removed), func(k string) bool { return !removedLocal[k] })
		}
		status := sdk.StatusRemoved
		if len(removed) == 0 {
			status = sdk.StatusSkipped
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: miseChanges(removed, "removed"),
		})
	}
	return results, nil
}

func (m *MisePlugin) unuseWithArgs(ctx context.Context, settings MiseSettings, baseArgs, keys []string) error {
	m.logger.Printf("Removing tools with Mise: %s\n", strings.Join(keys, ", "))
	if err := m.runMise(ctx, settings, nil, append(baseArgs, keys...)...); err != nil {
		m.logger.Warning("Failed to remove tools %s: %v", strings.Join(keys, ", "), err)
		return err
	}
	m.logger.Success("Removed tools: %s", strings.Join(keys, ", "))
	return nil
}

// groupGlobalRemovalPaths removes each global pin from its own file (#616).
// Use --global for tools with no known source, never an unscoped unuse.
func (m *MisePlugin) groupGlobalRemovalPaths(ctx context.Context, settings MiseSettings, keys []string) []sourceGroup {
	listed, _, err := m.pinsInScope(ctx, settings, true)
	if err != nil {
		return []sourceGroup{{keys: keys}}
	}
	groups, missing := groupBySource(listed, keys)
	if len(missing) > 0 {
		groups = append(groups, sourceGroup{keys: missing})
	}
	return groups
}

// handleUpgrade upgrades Mise tools with one mise upgrade call per scope, so
// each item upgrades the pin in its own config (#907).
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
		if err := m.runMise(ctx, settings, nil, "upgrade"); err != nil {
			return nil, fmt.Errorf("failed to update tools: %w", err)
		}
		m.logger.Success("Mise tools updated successfully")
		return []sdk.Result{{Item: "mise", Status: sdk.StatusUpgraded}}, nil
	}

	resolved, err := m.resolveItems(items, settings)
	if err != nil {
		return nil, err
	}

	itemTargets := make([][]string, len(resolved))
	for i, item := range resolved {
		for _, spec := range item.primary {
			t, err := spec.UpgradeTarget()
			if err != nil {
				return nil, err
			}
			itemTargets[i] = append(itemTargets[i], t)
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
	// A tool with no pin in the item's scope is absent there and is skipped:
	// upgrading a versioned target would install it anyway (#907).
	upgraded := make([][]string, len(resolved))
	var projectKeys []string
	if slices.ContainsFunc(itemTargets, func(t []string) bool { return len(t) > 0 }) {
		if err := m.checkAvailable(); err != nil {
			return nil, err
		}
		pinsIn := m.pinsLookup(ctx, settings)
		for i, item := range resolved {
			if len(item.primary) == 0 {
				continue
			}
			pins, _, err := pinsIn(item.global)
			if err != nil {
				return nil, err
			}
			for j, spec := range item.primary {
				key, err := spec.ToolKey()
				if err != nil {
					return nil, err
				}
				if len(lookupListedEntries(pins, key)) > 0 {
					upgraded[i] = append(upgraded[i], itemTargets[i][j])
					if !item.global {
						projectKeys = append(projectKeys, key)
					}
				}
			}
		}
	}
	// Refuse a project upgrade before any scope is upgraded (#1134).
	// --no-global must also know about an in-project global write target.
	var projectEnv []string
	if len(projectKeys) > 0 {
		if projectEnv, err = m.projectUpgradeEnv(ctx, settings, projectKeys); err != nil {
			return nil, err
		}
	}
	for _, group := range groupByScope(resolved, func(i int) []string { return upgraded[i] }) {
		targets := group.specs
		if len(targets) == 0 {
			continue
		}
		env := globalScopeEnv(settings)
		if !group.global {
			env = projectEnv
		}
		m.logger.Printf("Updating tools with Mise: %s\n", strings.Join(targets, ", "))
		if err := m.runMise(ctx, settings, env, upgradeArgs(group.global, targets)...); err != nil {
			return nil, fmt.Errorf("failed to update tools %s: %w", strings.Join(targets, ", "), err)
		}
		m.logger.Success("Updated tools: %s", strings.Join(targets, ", "))
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		status := sdk.StatusUpgraded
		if len(upgraded[i]) == 0 {
			status = sdk.StatusSkipped
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: miseChanges(upgraded[i], "upgraded"),
		})
	}
	return results, nil
}

// handleSearch searches for available tools.
func (m *MisePlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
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
	if err := m.runMise(ctx, settings, nil, "plugins", "ls-remote", searchTerm); err != nil {
		return nil, fmt.Errorf("failed to search for tools: %w", err)
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

// handleList lists installed tools in one mise call.
func (m *MisePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []MiseItem, settings MiseSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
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
	if err := m.runMise(ctx, settings, nil, args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "mise", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks whether each requested item's tools are installed
// and pinned in the config of the item's scope. When mise itself is missing,
// every item reports not_installed with exit 0.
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

	installedIn := m.installedLookup(ctx, settings)
	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		allInstalled, err := installedIn(item.global, item.allSpecs)
		if err != nil {
			return nil, err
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

// mise treats an ignored-config entry containing * ? [ { as a glob, so a path
// such as app/[slug]/mise.toml would not match itself. A one-character class
// matches exactly that character, also on Windows, where \ is a separator.
var miseGlobReplacer = strings.NewReplacer(
	"*", "[*]",
	"?", "[?]",
	"[", "[[]",
	"]", "[]]",
	"{", "[{]",
	"}", "[}]",
)

// trackedConfigs lists config files mise has tracked across projects.
// It returns nil, so the caller's listing isn't narrowed, on error and when
// narrowing would replace an ignore list from a miserc file.
func (m *MisePlugin) trackedConfigs(ctx context.Context, settings MiseSettings) []string {
	if miseEnvValue(settings, "MISE_IGNORED_CONFIG_PATHS") == "" && misercIgnoresConfigs(settings) {
		return nil
	}
	out, err := m.runMiseOutput(ctx, settings, nil, "-C", outsideProjectDir(), "config", "ls", "--tracked-configs")
	if err != nil {
		return nil
	}
	var paths []string
	for line := range strings.Lines(out) {
		p := strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(p) != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// misercIgnoresConfigs reports whether a miserc file mentions
// ignored_config_paths. mise doesn't print that list, and setting the
// environment variable would replace it and load the files it hides. mise
// looks for miserc files from the real working directory, even with -C.
func misercIgnoresConfigs(settings MiseSettings) bool {
	var files []string
	addDir := func(dir string, names ...string) {
		for _, name := range names {
			files = append(files, filepath.Join(dir, name))
		}
	}
	configDir := cmp.Or(miseEnvValue(settings, "MISE_CONFIG_DIR"),
		filepath.Join(cmp.Or(os.Getenv("XDG_CONFIG_HOME"), expandHomePath("~/.config")), "mise"))
	systemDir := cmp.Or(miseEnvValue(settings, "MISE_SYSTEM_CONFIG_DIR"), miseEnvValue(settings, "MISE_SYSTEM_DIR"), "/etc/mise")
	for _, dir := range []string{configDir, systemDir} {
		addDir(expandHomePath(dir), "miserc.toml", "miserc.local.toml")
	}
	if dir, err := os.Getwd(); err == nil {
		for {
			addDir(dir, ".miserc.toml", ".miserc.local.toml", filepath.Join(".config", "miserc.toml"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return slices.ContainsFunc(files, func(path string) bool {
		content, err := os.ReadFile(path)
		return err == nil && bytes.Contains(content, []byte("ignored_config_paths"))
	})
}

// miseEnvValue returns the value of key that mise runs with: plugin settings
// win over the process environment.
func miseEnvValue(settings MiseSettings, key string) string {
	value := os.Getenv(key)
	if env, err := miseEnv(settings); err == nil {
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, key+"="); ok {
				value = v
			}
		}
	}
	return value
}

// ignoredConfigPathsEnv builds MISE_IGNORED_CONFIG_PATHS hiding tracked config
// files outside the item's scope while keeping any user-configured entries.
func ignoredConfigPathsEnv(settings MiseSettings, loaded, tracked []string) (string, bool) {
	var unrelated []string
	seen := make(map[string]bool)
	for _, p := range tracked {
		// Neither a list separator nor, in a Unix glob, a backslash can be
		// written literally.
		if strings.ContainsRune(p, os.PathListSeparator) || (os.PathSeparator != '\\' && strings.Contains(p, `\`)) {
			continue
		}
		if slices.ContainsFunc(loaded, func(l string) bool { return samePath(l, p) }) {
			continue
		}
		escaped := miseGlobReplacer.Replace(p)
		if seen[escaped] {
			continue
		}
		seen[escaped] = true
		unrelated = append(unrelated, escaped)
	}
	if len(unrelated) == 0 {
		return "", false
	}
	var parts []string
	if existing := miseEnvValue(settings, "MISE_IGNORED_CONFIG_PATHS"); existing != "" {
		parts = append(parts, existing)
	}
	parts = append(parts, unrelated...)
	return "MISE_IGNORED_CONFIG_PATHS=" + strings.Join(parts, string(os.PathListSeparator)), true
}

// --all-sources associates each installed version with every config that
// requests it, including shadowed pins. Unrelated tracked configs are hidden
// with MISE_IGNORED_CONFIG_PATHS so they cannot slow down or break resolution
// for the item's scope; specIsInstalled still checks the source path against
// the scope in case narrowing is skipped or retried without it (#1079).
func (m *MisePlugin) installedTools(ctx context.Context, settings MiseSettings, global bool, loaded, tracked []string) (map[string][]miseListEntry, error) {
	args := []string{"ls", "--installed", "--all-sources", "--json"}
	var baseEnv []string
	if global {
		// A global check must work even in an untrusted or invalid project.
		args = append([]string{"-C", outsideProjectDir()}, args...)
		baseEnv = globalScopeEnv(settings)
	}
	env := baseEnv
	narrowed := false
	if ignored, ok := ignoredConfigPathsEnv(settings, loaded, tracked); ok {
		env = append(slices.Clone(baseEnv), ignored)
		narrowed = true
	}
	output, err := m.runMiseOutput(ctx, settings, env, args...)
	if err != nil && narrowed && ctx.Err() == nil {
		// Retry without our added ignore paths: covers an environment too
		// large to exec.
		output, err = m.runMiseOutput(ctx, settings, baseEnv, args...)
	}
	if err != nil {
		// The SDK's cmd.Output keeps stderr on ExitError. With custom
		// environment settings runMiseOutput includes it in the message.
		message := err.Error()
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && len(exitErr.Stderr) > 0 {
			message = string(exitErr.Stderr)
		}
		// clap may color the flag name, so match the parts separately.
		if strings.Contains(message, "unexpected argument") && strings.Contains(message, "--all-sources") {
			return nil, fmt.Errorf("installed checks require mise 2026.11.10 or newer for --all-sources: upgrade mise with 'mise self-update' or your package manager: %w", err)
		}
		return nil, fmt.Errorf("failed to list mise tools: %w", err)
	}
	var listed map[string][]miseListEntry
	if strings.TrimSpace(output) != "" {
		if err := json.Unmarshal([]byte(output), &listed); err != nil {
			return nil, fmt.Errorf("failed to parse mise ls --installed --all-sources --json output: %w", err)
		}
	}
	return listed, nil
}

// minAllSourcesMise is the first mise release whose ls --all-sources keeps
// every tool when two tools share a version string (jdx/mise#15833).
// 2026.2.7 through 2026.11.9 drop such rows, so the plugin would report an
// installed tool as missing and reinstall it on every run (#1077).
var minAllSourcesMise = [3]int{2026, 11, 10}

var miseVersionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// parseMiseVersion reads the calendar version at the start of mise --version
// output, such as "2026.12.3 linux-x64 (2026-12-04)".
func parseMiseVersion(output string) ([3]int, bool) {
	match := miseVersionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if match == nil {
		return [3]int{}, false
	}
	var version [3]int
	for i := range version {
		n, err := strconv.Atoi(match[i+1])
		if err != nil {
			return [3]int{}, false
		}
		version[i] = n
	}
	return version, true
}

// checkAllSourcesMise refuses installed checks on a mise whose
// ls --all-sources drops rows. A version it cannot read is let through, and
// the ls call then reports any real failure.
func (m *MisePlugin) checkAllSourcesMise(ctx context.Context, settings MiseSettings) error {
	output, err := m.runMiseOutput(ctx, settings, nil, "--version")
	if err != nil {
		return nil //nolint:nilerr // the ls call that follows reports a real failure
	}
	version, ok := parseMiseVersion(output)
	if !ok || slices.Compare(version[:], minAllSourcesMise[:]) >= 0 {
		return nil
	}
	return fmt.Errorf("installed checks require mise %d.%d.%d or newer, found %d.%d.%d: upgrade mise with 'mise self-update' or your package manager",
		minAllSourcesMise[0], minAllSourcesMise[1], minAllSourcesMise[2], version[0], version[1], version[2])
}

func (m *MisePlugin) installedLookup(ctx context.Context, settings MiseSettings) func(bool, []MiseToolSpec) (bool, error) {
	pinsIn := m.pinsLookup(ctx, settings)
	cache := make(map[bool]map[string][]miseListEntry)
	versionChecked := false
	var (
		tracked       []string
		trackedLoaded bool
	)
	return func(global bool, specs []MiseToolSpec) (bool, error) {
		if !versionChecked {
			if err := m.checkAllSourcesMise(ctx, settings); err != nil {
				return false, err
			}
			versionChecked = true
		}
		pins, loaded, err := pinsIn(global)
		if err != nil {
			return false, err
		}
		listed, ok := cache[global]
		if !ok {
			if !trackedLoaded {
				tracked = m.trackedConfigs(ctx, settings)
				trackedLoaded = true
			}
			listed, err = m.installedTools(ctx, settings, global, loaded, tracked)
			if err != nil {
				return false, err
			}
			cache[global] = listed
		}
		for _, spec := range specs {
			if !specIsInstalled(listed, pins, spec) {
				return false, nil
			}
		}
		return true, nil
	}
}

func lookupListedEntries[T any](listed map[string][]T, key string) []T {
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

func specIsInstalled(listed map[string][]miseListEntry, pins pinSources, spec MiseToolSpec) bool {
	key, err := spec.ToolKey()
	if err != nil {
		return false
	}
	paths := lookupListedEntries(pins, key)
	for _, entry := range lookupListedEntries(listed, key) {
		if !entry.Installed {
			continue
		}
		for _, source := range entry.Sources {
			if versionMatches(spec.Version, source.RequestedVersion, entry.Version) &&
				slices.ContainsFunc(paths, func(path string) bool { return samePath(path, source.Path) }) {
				return true
			}
		}
	}
	return false
}

func versionMatches(want, requested, installed string) bool {
	if want == "" || want == "latest" || want == "lts" {
		return true
	}
	if requested == want || installed == want {
		return true
	}
	cleanWant := strings.TrimPrefix(want, "v")
	cleanHave := strings.TrimPrefix(installed, "v")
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
