package main

import (
	"context"
	"encoding/json"
	"errors"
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

// miseWorkingDir returns the directory mise works in: DevEx's own, or the one
// MISE_CD names, relative to DevEx's (#1131).
func miseWorkingDir(settings MiseSettings) (string, error) {
	dir := miseEnvValue(settings, "MISE_CD")
	if !filepath.IsAbs(dir) {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to resolve the working directory: %w", err)
		}
		if dir == "" {
			return wd, nil
		}
		dir = wd + string(filepath.Separator) + dir
	}
	// Like mise's chdir, step out of a symlinked directory's real location.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved, nil
	}
	return filepath.Clean(dir), nil
}

// fromMiseDir resolves a relative path the way mise does when MISE_CD moves it
// away from DevEx's working directory.
func fromMiseDir(settings MiseSettings, path string) string {
	if path == "" || filepath.IsAbs(path) || miseEnvValue(settings, "MISE_CD") == "" {
		return path
	}
	dir, err := miseWorkingDir(settings)
	if err != nil {
		return path
	}
	return filepath.Join(dir, path)
}

type miseConfigFile struct {
	Path  string   `json:"path"`
	Tools []string `json:"tools"`
}

// configFiles keeps each file's tools separate. A merged mise ls result can
// hide a pin behind an environment override or a higher-priority file.
func (m *MisePlugin) configFiles(ctx context.Context, settings MiseSettings, env []string, prefix ...string) ([]miseConfigFile, error) {
	args := append(slices.Clone(prefix), "config", "ls", "--json")
	out, err := m.runMiseOutput(ctx, settings, env, args...)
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
	return slices.DeleteFunc(files, func(f miseConfigFile) bool { return strings.TrimSpace(f.Path) == "" }), nil
}

type projectScope struct {
	dir    string
	files  []miseConfigFile
	global []miseConfigFile
	loaded []miseConfigFile
}

func (p projectScope) isGlobal(path string) bool {
	return slices.ContainsFunc(p.global, func(g miseConfigFile) bool { return samePath(g.Path, path) })
}

// config ls also includes files imported by [env] _.file. Only mise
// configs can establish a project without declaring any tools.
func isMiseConfig(path string) bool {
	name := filepath.Base(path)
	if name == ".tool-versions" {
		return true
	}
	if filepath.Ext(name) != ".toml" {
		return false
	}
	// mise reads config.*.toml only inside a mise or .mise directory; a bare
	// config.toml elsewhere is an [env] _.file import.
	if parent := filepath.Base(filepath.Dir(path)); strings.HasPrefix(name, "config.") && (parent == "mise" || parent == ".mise") {
		return true
	}
	return strings.HasPrefix(strings.TrimPrefix(name, "."), "mise.") || isConfigFragment(path)
}

func isConfigFragment(path string) bool {
	dir := filepath.Dir(path)
	return filepath.Base(dir) == "conf.d" || filepath.Base(filepath.Dir(dir)) == "conf.d"
}

// nearestProject keeps only the nearest root's files, even when a global
// write target in that directory shadows a pin in another project file.
func (m *MisePlugin) nearestProject(ctx context.Context, settings MiseSettings) (projectScope, error) {
	wd, err := miseWorkingDir(settings)
	if err != nil {
		return projectScope{}, err
	}
	env := userGlobalEnv(settings)
	global, err := m.configFiles(ctx, settings, env, "-C", outsideProjectDir())
	if err != nil {
		return projectScope{}, err
	}
	// Reserve explicit paths even before mise creates the files.
	for _, path := range []string{resolveWriteTargetTools(settings), globalConfigPath(settings)} {
		if path != "" {
			global = append(global, miseConfigFile{Path: path})
		}
	}
	loaded, err := m.configFiles(ctx, settings, env)
	if err != nil {
		return projectScope{}, err
	}
	home, _ := os.UserHomeDir()
	project := projectScope{global: global, loaded: loaded}
	for _, f := range loaded {
		if len(f.Tools) == 0 && !isMiseConfig(f.Path) {
			continue
		}
		root := projectRoot(f.Path)
		if samePath(root, home) || !isWithin(wd, root) {
			continue
		}
		if project.isGlobal(f.Path) {
			// Keep the loaded name too, in case it symlinks to a global file.
			project.global = append(project.global, f)
			continue
		}
		if len(root) > len(project.dir) {
			project.dir = root
			project.files = nil
		}
		if samePath(root, project.dir) {
			project.files = append(project.files, f)
		}
	}
	if project.dir == "" {
		project.dir = wd
	}
	return project, nil
}

func globalConfigPath(settings MiseSettings) string {
	for key, value := range settings.Settings {
		if strings.EqualFold(strings.ReplaceAll(key, ".", "_"), "global_config_file") {
			return fromMiseDir(settings, expandHomePath(fmt.Sprint(value)))
		}
	}
	return fromMiseDir(settings, expandHomePath(os.Getenv("MISE_GLOBAL_CONFIG_FILE")))
}

// userGlobalEnv makes the user's global config path absolute. mise resolves a
// relative one from its working directory, which -C changes, and lists it as
// written, so it could pass for a project file (#1131).
func userGlobalEnv(settings MiseSettings) []string {
	path := globalConfigPath(settings)
	if path == "" {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	return []string{"MISE_GLOBAL_CONFIG_FILE=" + abs}
}

// mise use --path <directory> can select a global file inside that directory.
// In a shared directory name the project file explicitly or refuse the write.
func (p projectScope) writePath() (string, error) {
	if home, err := os.UserHomeDir(); err == nil && samePath(p.dir, home) {
		return "", fmt.Errorf("project-scoped (global: false) mise tools need a project directory: run DevEx from the project, not the home directory")
	}
	if !slices.ContainsFunc(p.global, func(g miseConfigFile) bool { return samePath(projectRoot(g.Path), p.dir) }) {
		return p.dir, nil
	}
	// mise lists higher-priority overrides first. Idiomatic files and
	// conf.d fragments can supply pins, but aren't base write targets.
	for _, file := range slices.Backward(p.files) {
		if isMiseConfig(file.Path) && !isConfigFragment(file.Path) {
			return file.Path, nil
		}
	}
	base := filepath.Join(p.dir, "mise.toml")
	if p.isGlobal(base) {
		return "", fmt.Errorf("project install could overwrite global mise config %s: move the global file or create a separate project config in %s", base, p.dir)
	}
	return base, nil
}

// projectRoot maps a project config file to its project directory:
// proj/mise.toml, proj/.mise/config.toml, proj/.config/mise.toml,
// proj/.config/mise/mise.toml, proj/.config/mise/conf.d/x.toml and
// proj/mise/conf.d/git/mise.toml all map to proj.
func projectRoot(path string) string {
	dir := filepath.Dir(path)
	name := filepath.Base(path)
	nested := strings.HasPrefix(name, "config.") ||
		(strings.HasPrefix(name, "mise.") && filepath.Base(dir) == "mise" && filepath.Base(filepath.Dir(dir)) == ".config")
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
	} else if errors.Is(err, os.ErrNotExist) && filepath.Dir(p) != p {
		// A reserved config may not exist yet, but its parents can be links.
		return filepath.Join(canonicalPath(filepath.Dir(p)), filepath.Base(p))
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
		project, err := m.nearestProject(ctx, settings)
		if err != nil {
			return nil, err
		}
		path, err := project.writePath()
		if err != nil {
			return nil, err
		}
		return []string{"--path", path}, nil
	}
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return []string{"--global"}, nil
	}
	return []string{"--path", writeTarget}, nil
}

func ensureWriteTargetDir(settings MiseSettings) error {
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return nil
	}
	dir := filepath.Dir(writeTarget)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create mise write_targets directory %s: %w", dir, err)
	}
	return nil
}

// globalScopeEnv makes mise treat write_targets.tools as global. Resolve
// relative paths here, before -C changes the directory for global lookups.
func globalScopeEnv(settings MiseSettings) []string {
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		writeTarget = globalConfigPath(settings)
	}
	if writeTarget == "" {
		return nil
	}
	if abs, err := filepath.Abs(writeTarget); err == nil {
		writeTarget = abs
	}
	return []string{"MISE_GLOBAL_CONFIG_FILE=" + writeTarget}
}

// projectUpgradeEnv returns the environment for `mise upgrade --no-global`.
// When mise reads write_targets.tools as project config, setting
// MISE_GLOBAL_CONFIG_FILE to it keeps it out of the upgrade. mise has only
// one global file setting, so the override also unmasks the user's own
// global file if mise then reads that file as project config (#1078). In
// that case mise keeps the user's global file, and the upgrade is refused
// if the write target pins one of keys.
func (m *MisePlugin) projectUpgradeEnv(ctx context.Context, settings MiseSettings, keys []string) ([]string, error) {
	writeTarget := resolveWriteTargetTools(settings)
	if writeTarget == "" {
		return nil, nil
	}
	root := []string{"-C", outsideProjectDir()}
	userEnv := userGlobalEnv(settings)
	userGlobal, err := m.configFiles(ctx, settings, userEnv, root...)
	if err != nil {
		return nil, err
	}
	loaded, err := m.configFiles(ctx, settings, userEnv)
	if err != nil {
		return nil, err
	}
	var target *miseConfigFile
	for i, f := range loaded {
		if samePath(f.Path, writeTarget) && !containsPath(userGlobal, f.Path) {
			target = &loaded[i]
			break
		}
	}
	if target == nil {
		// mise already keeps the write target out of a project upgrade.
		return nil, nil
	}
	env := globalScopeEnv(settings)
	overrideGlobal, err := m.configFiles(ctx, settings, env, root...)
	if err != nil {
		return nil, err
	}
	overrideLoaded, err := m.configFiles(ctx, settings, env)
	if err != nil {
		return nil, err
	}
	for _, g := range userGlobal {
		if samePath(g.Path, writeTarget) || !containsPath(overrideLoaded, g.Path) || containsPath(overrideGlobal, g.Path) {
			continue
		}
		pins := make(pinSources)
		for _, key := range target.Tools {
			pins[key] = append(pins[key], target.Path)
		}
		for _, key := range keys {
			if len(lookupListedEntries(pins, key)) > 0 {
				return nil, fmt.Errorf("project upgrade of %s would change global mise config: mise reads write_targets.tools %s as project config, and keeping it out would expose your global config %s instead: move write_targets.tools where mise doesn't read it as project config, such as ~/.config/mise/conf.d", key, target.Path, g.Path)
			}
		}
		return nil, nil
	}
	return env, nil
}

func containsPath(files []miseConfigFile, path string) bool {
	return slices.ContainsFunc(files, func(f miseConfigFile) bool { return samePath(f.Path, path) })
}

// upgradeArgs returns the `mise upgrade` invocation that upgrades only the
// pins of one scope.
func upgradeArgs(global bool, targets []string) []string {
	scope := "--no-global"
	if global {
		scope = "--global"
	}
	return append([]string{"upgrade", scope}, targets...)
}

// pinSources maps a tool key to every config file that pins it.
type pinSources map[string][]string

type scopePins struct {
	pins   pinSources
	loaded []string
}

func configFilePaths(files []miseConfigFile) []string {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if f.Path != "" {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

func (m *MisePlugin) pinsInScope(ctx context.Context, settings MiseSettings, global bool) (pinSources, []string, error) {
	var files []miseConfigFile
	var loaded []string
	if global {
		var err error
		files, err = m.configFiles(ctx, settings, globalScopeEnv(settings), "-C", outsideProjectDir())
		if err != nil {
			return nil, nil, err
		}
		loaded = configFilePaths(files)
	} else {
		project, err := m.nearestProject(ctx, settings)
		if err != nil {
			return nil, nil, err
		}
		files = project.files
		// Keep every loaded config (including parent and global files) visible
		// so mise still reads their settings such as trusted_config_paths.
		loaded = append(configFilePaths(project.loaded), configFilePaths(project.global)...)
	}
	pins := make(pinSources)
	target := resolveWriteTargetTools(settings)
	for _, f := range files {
		if global && target != "" && !samePath(f.Path, target) {
			continue
		}
		for _, key := range f.Tools {
			pins[key] = append(pins[key], f.Path)
		}
	}
	return pins, loaded, nil
}

// pinsLookup returns pinsInScope with one listing per scope.
func (m *MisePlugin) pinsLookup(ctx context.Context, settings MiseSettings) func(global bool) (pinSources, []string, error) {
	cache := make(map[bool]scopePins)
	return func(global bool) (pinSources, []string, error) {
		if cached, ok := cache[global]; ok {
			return cached.pins, cached.loaded, nil
		}
		pins, loaded, err := m.pinsInScope(ctx, settings, global)
		if err != nil {
			return nil, nil, err
		}
		cache[global] = scopePins{pins: pins, loaded: loaded}
		return pins, loaded, nil
	}
}

type sourceGroup struct {
	path string
	keys []string
}

// groupBySource groups tool keys by the config files that pin them in listed.
// Keys with no pinning config are returned in missing.
func groupBySource(listed pinSources, keys []string) (groups []sourceGroup, missing []string) {
	groupIdx := make(map[string]int)
	for _, key := range keys {
		var found bool
		seenPath := make(map[string]bool)
		for _, p := range lookupListedEntries(listed, key) {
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
