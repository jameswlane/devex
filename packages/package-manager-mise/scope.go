package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Project scope (global: false) is resolved explicitly instead of letting mise
// pick a config from the working directory: a bare `mise use` from the home
// directory writes the global config, and a bare `mise unuse` falls back to
// the global pin when the project has none (#907).

// outsideProjectDir returns the filesystem root of the working directory.
// mise run there (`mise -C <dir>`) loads only the global and system config, so
// a project pin can't hide a global one.
func outsideProjectDir() string {
	wd, err := os.Getwd()
	if err != nil {
		wd = os.TempDir()
	}
	return filepath.VolumeName(wd) + string(filepath.Separator)
}

type miseConfigFile struct {
	Path string `json:"path"`
}

// configPaths lists the config files mise loads, from `mise config ls --json`.
// prefix holds global flags such as -C <dir>.
func (m *MisePlugin) configPaths(ctx context.Context, settings MiseSettings, prefix ...string) ([]string, error) {
	args := append(slices.Clone(prefix), "config", "ls", "--json")
	out, err := m.runMiseOutput(ctx, settings, nil, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list mise config files: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var files []miseConfigFile
	if err := json.Unmarshal([]byte(out), &files); err != nil {
		return nil, fmt.Errorf("failed to parse mise config ls --json output: %w", err)
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if p := strings.TrimSpace(f.Path); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// nearestProject returns the directory of the nearest project mise config
// above the working directory, and whether there is one. Global config files
// don't count, even when they sit below the home directory.
func (m *MisePlugin) nearestProject(ctx context.Context, settings MiseSettings) (string, bool, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", false, fmt.Errorf("failed to resolve the working directory: %w", err)
	}
	global, err := m.configPaths(ctx, settings, "-C", outsideProjectDir())
	if err != nil {
		return "", false, err
	}
	// The write_targets.tools file holds global pins even inside a project.
	if writeTarget := resolveWriteTargetTools(settings); writeTarget != "" {
		global = append(global, writeTarget)
	}
	loaded, err := m.configPaths(ctx, settings)
	if err != nil {
		return "", false, err
	}
	home, _ := os.UserHomeDir()
	best := ""
	for _, p := range loaded {
		if slices.ContainsFunc(global, func(g string) bool { return samePath(g, p) }) {
			continue
		}
		root := projectRoot(p)
		// mise never treats the home directory as a project.
		if samePath(root, home) {
			continue
		}
		if isWithin(wd, root) && len(root) > len(best) {
			best = root
		}
	}
	return best, best != "", nil
}

// projectConfigDir returns the nearest project's directory, or the working
// directory when there is no project. The home directory is refused: mise
// doesn't read a config there as project config. `mise use --path <dir>` then writes the
// config file mise would pick in that directory, and never the global config.
func (m *MisePlugin) projectConfigDir(ctx context.Context, settings MiseSettings) (string, error) {
	dir, ok, err := m.nearestProject(ctx, settings)
	if err != nil || ok {
		return dir, err
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to resolve the working directory: %w", err)
	}
	if home, err := os.UserHomeDir(); err == nil && samePath(wd, home) {
		return "", fmt.Errorf("project-scoped (global: false) mise tools need a project directory: run DevEx from the project, not the home directory")
	}
	return wd, nil
}

// projectRoot maps a project config file to its project directory:
// proj/mise.toml, proj/.mise/config.toml, proj/.config/mise.toml,
// proj/.config/mise/conf.d/x.toml and proj/mise/conf.d/git/mise.toml all map
// to proj.
func projectRoot(path string) string {
	dir := filepath.Dir(path)
	nested := strings.HasPrefix(filepath.Base(path), "config.")
	// A folder fragment: proj/mise/conf.d/<name>/mise.toml.
	if filepath.Base(filepath.Dir(dir)) == "conf.d" {
		dir = filepath.Dir(dir)
	}
	if filepath.Base(dir) == "conf.d" {
		dir = filepath.Dir(dir)
		nested = true
	}
	if base := filepath.Base(dir); nested && (base == "mise" || base == ".mise") {
		dir = filepath.Dir(dir)
	}
	if filepath.Base(dir) == ".config" {
		dir = filepath.Dir(dir)
	}
	return dir
}

func canonicalPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca, cb := canonicalPath(a), canonicalPath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// isWithin reports whether child is parent or a directory below it.
func isWithin(child, parent string) bool {
	rel, err := filepath.Rel(canonicalPath(parent), canonicalPath(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// useScopeArgs returns the `mise use` flags that write an item's pin to the
// config of its scope.
func (m *MisePlugin) useScopeArgs(ctx context.Context, settings MiseSettings, global bool) ([]string, error) {
	if !global {
		dir, err := m.projectConfigDir(ctx, settings)
		if err != nil {
			return nil, err
		}
		return []string{"--path", dir}, nil
	}
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return []string{"--global"}, nil
	}
	if dir := filepath.Dir(writeTarget); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create mise write_targets directory %s: %w", dir, err)
		}
	}
	return []string{"--path", writeTarget}, nil
}

// globalScopeEnv makes mise load write_targets.tools as the global config, so
// global-scope commands read and upgrade exactly that file.
func globalScopeEnv(settings MiseSettings) []string {
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return nil
	}
	if abs, err := filepath.Abs(writeTarget); err == nil {
		writeTarget = abs
	}
	return []string{"MISE_GLOBAL_CONFIG_FILE=" + writeTarget}
}

// upgradeArgs returns the `mise upgrade` invocation that upgrades only the
// pins of one scope. Global scope runs with globalScopeEnv.
func upgradeArgs(global bool, targets []string) []string {
	scope := "--no-global"
	if global {
		scope = "--global"
	}
	return append([]string{"upgrade", scope}, targets...)
}

// pinsInScope lists the tools pinned by the config of one scope: the global
// config (write_targets.tools when set), or the nearest project's config
// files. installed limits it to installed versions. A project pin never
// stands in for a global one, nor the other way round.
func (m *MisePlugin) pinsInScope(ctx context.Context, settings MiseSettings, global, installed bool) (map[string][]miseListEntry, error) {
	flags := []string{"--project"}
	if global {
		flags = []string{"--global"}
	}
	if installed {
		flags = append(flags, "--installed")
	}
	flags = append(flags, "--json")
	if global {
		// From outside any project, so a project pin can't hide the global one.
		return m.listTools(ctx, settings, globalScopeEnv(settings), append([]string{"-C", outsideProjectDir(), "ls"}, flags...)...)
	}
	root, ok, err := m.nearestProject(ctx, settings)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string][]miseListEntry{}, nil
	}
	// --project sees the project's pins even under a global override file.
	listed, err := m.listTools(ctx, settings, nil, append([]string{"ls"}, flags...)...)
	if err != nil {
		return nil, err
	}
	writeTarget := resolveWriteTargetTools(settings)
	pinned := make(map[string][]miseListEntry, len(listed))
	for key, entries := range listed {
		for _, entry := range entries {
			p := entry.Source.Path
			if p != "" && samePath(projectRoot(p), root) && !samePath(p, writeTarget) {
				pinned[key] = append(pinned[key], entry)
			}
		}
	}
	return pinned, nil
}

// pinsLookup returns pinsInScope with one listing per scope.
func (m *MisePlugin) pinsLookup(ctx context.Context, settings MiseSettings, installed bool) func(global bool) (map[string][]miseListEntry, error) {
	cache := make(map[bool]map[string][]miseListEntry)
	return func(global bool) (map[string][]miseListEntry, error) {
		if listed, ok := cache[global]; ok {
			return listed, nil
		}
		listed, err := m.pinsInScope(ctx, settings, global, installed)
		if err != nil {
			return nil, err
		}
		cache[global] = listed
		return listed, nil
	}
}

type sourceGroup struct {
	path string
	keys []string
}

// groupBySource groups tool keys by the config files that pin them in listed.
// Keys with no pinning config are returned in missing.
func groupBySource(listed map[string][]miseListEntry, keys []string) (groups []sourceGroup, missing []string) {
	groupIdx := make(map[string]int)
	for _, key := range keys {
		var found bool
		seenPath := make(map[string]bool)
		for _, entry := range lookupListedEntries(listed, key) {
			p := strings.TrimSpace(entry.Source.Path)
			if p == "" || seenPath[p] {
				continue
			}
			seenPath[p] = true
			found = true
			idx, ok := groupIdx[p]
			if !ok {
				idx = len(groups)
				groupIdx[p] = idx
				groups = append(groups, sourceGroup{path: p})
			}
			groups[idx].keys = append(groups[idx].keys, key)
		}
		if !found {
			missing = append(missing, key)
		}
	}
	return groups, missing
}
