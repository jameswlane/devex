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
	out, err := m.runMiseOutput(ctx, settings, args...)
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

// projectConfigDir returns the directory of the nearest project mise config
// above the working directory, or the working directory itself when there is
// none. `mise use --path <dir>` then writes the config file mise would pick in
// that directory, and never the global config.
func (m *MisePlugin) projectConfigDir(ctx context.Context, settings MiseSettings) (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to resolve the working directory: %w", err)
	}
	global, err := m.configPaths(ctx, settings, "-C", outsideProjectDir())
	if err != nil {
		return "", err
	}
	loaded, err := m.configPaths(ctx, settings)
	if err != nil {
		return "", err
	}
	best := ""
	for _, p := range loaded {
		if slices.ContainsFunc(global, func(g string) bool { return samePath(g, p) }) {
			continue
		}
		root := projectRoot(p)
		if isWithin(wd, root) && len(root) > len(best) {
			best = root
		}
	}
	if best == "" {
		return wd, nil
	}
	return best, nil
}

// projectRoot maps a project config file to its project directory:
// proj/mise.toml, proj/.mise/config.toml, proj/.config/mise.toml and
// proj/.config/mise/conf.d/x.toml all map to proj.
func projectRoot(path string) string {
	dir := filepath.Dir(path)
	nested := strings.HasPrefix(filepath.Base(path), "config.")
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

// upgradeArgs returns the `mise upgrade` invocation that upgrades only the
// pins of one scope: the global config, the write_targets.tools file, or the
// project config.
func upgradeArgs(global bool, writeTarget string, targets []string) []string {
	var args []string
	switch {
	case !global:
		args = []string{"upgrade", "--no-global"}
	case writeTarget != "":
		args = []string{"-C", filepath.Dir(writeTarget), "upgrade"}
	default:
		args = []string{"upgrade", "--global"}
	}
	return append(args, targets...)
}

// installedInScope lists the installed tools pinned by the config of one
// scope, so a project pin can't satisfy a global item or the other way round.
func (m *MisePlugin) installedInScope(ctx context.Context, settings MiseSettings, global bool) (map[string][]miseListEntry, error) {
	if !global {
		return m.listTools(ctx, settings, "ls", "--no-global", "--installed", "--json")
	}
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return m.listTools(ctx, settings, "-C", outsideProjectDir(), "ls", "--global", "--installed", "--json")
	}
	dir := filepath.Dir(writeTarget)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return map[string][]miseListEntry{}, nil
	}
	listed, err := m.listTools(ctx, settings, "-C", dir, "ls", "--installed", "--json")
	if err != nil {
		return nil, err
	}
	pinned := make(map[string][]miseListEntry, len(listed))
	for key, entries := range listed {
		for _, entry := range entries {
			if samePath(entry.Source.Path, writeTarget) {
				pinned[key] = append(pinned[key], entry)
			}
		}
	}
	return pinned, nil
}

// installedLookup returns installedInScope with one mise call per scope.
func (m *MisePlugin) installedLookup(ctx context.Context, settings MiseSettings) func(global bool) (map[string][]miseListEntry, error) {
	cache := make(map[bool]map[string][]miseListEntry)
	return func(global bool) (map[string][]miseListEntry, error) {
		if listed, ok := cache[global]; ok {
			return listed, nil
		}
		listed, err := m.installedInScope(ctx, settings, global)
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
