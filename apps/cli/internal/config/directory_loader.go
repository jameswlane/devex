package config

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/fs"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ApplicationLoader loads an application catalog from configuration tiers ordered
// from lowest to highest precedence.
type ApplicationLoader interface {
	LoadApplications(configDirs []string) ([]types.CrossPlatformApp, error)
}

// FileApplicationLoader loads the canonical per-application directory tree.
type FileApplicationLoader struct{}

// LoadApplications loads applications/category/app.yaml files and merges overrides by name.
func (FileApplicationLoader) LoadApplications(configDirs []string) ([]types.CrossPlatformApp, error) {
	var apps []types.CrossPlatformApp
	for _, configDir := range configDirs {
		tierApps, err := loadCrossPlatformAppDirectory(filepath.Join(configDir, "applications"))
		if err != nil {
			return nil, err
		}
		apps = mergeApplications(apps, tierApps)
	}
	return apps, nil
}

func readConfigYAML(path string) ([]byte, error) {
	info, err := configoverlay.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", path, err)
	}
	if info.Size() > maxFileSize {
		return nil, fmt.Errorf("configuration file %s exceeds maximum size (%d bytes)", path, maxFileSize)
	}
	data, err := configoverlay.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

func validateAppShellActions(app types.CrossPlatformApp) error {
	if err := app.Hooks.Validate(); err != nil {
		return err
	}
	for _, opt := range app.Install {
		if err := opt.ValidateShellActions(); err != nil {
			return err
		}
	}
	return nil
}

func decodeSingleApp(data []byte, path, kind string) (types.CrossPlatformApp, error) {
	var app types.CrossPlatformApp
	if err := yaml.Unmarshal(data, &app); err != nil {
		return types.CrossPlatformApp{}, fmt.Errorf("decode %s config %s: %w", kind, path, err)
	}
	if strings.TrimSpace(app.Name) == "" {
		return types.CrossPlatformApp{}, fmt.Errorf("%s config %s must define name", kind, path)
	}
	if err := validateAppShellActions(app); err != nil {
		return types.CrossPlatformApp{}, fmt.Errorf("invalid shell actions for %s: %w", app.Name, err)
	}
	return app, nil
}

func loadCrossPlatformAppDirectory(dir string) ([]types.CrossPlatformApp, error) {
	files, err := configFilesIfPresent(dir, 4)
	if err != nil {
		return nil, err
	}

	apps := make([]types.CrossPlatformApp, 0, len(files))
	for _, relativePath := range files {
		path := filepath.Join(dir, relativePath)
		data, err := readConfigYAML(path)
		if err != nil {
			return nil, fmt.Errorf("load application config %s: %w", path, err)
		}
		app, err := decodeSingleApp(data, path, "application")
		if err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	return apps, nil
}

func loadEnvironmentAppDirectory(dir string) ([]types.CrossPlatformApp, error) {
	files, err := configFilesIfPresent(dir, 1)
	if err != nil {
		return nil, err
	}

	apps := make([]types.CrossPlatformApp, 0, len(files))
	for _, relativePath := range files {
		path := filepath.Join(dir, relativePath)
		data, err := readConfigYAML(path)
		if err != nil {
			return nil, fmt.Errorf("load environment config %s: %w", path, err)
		}
		app, err := decodeSingleApp(data, path, "environment")
		if err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	return apps, nil
}

func configFilesIfPresent(dir string, maxDepth int) ([]string, error) {
	added := overlayConfigFiles(dir, maxDepth)
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		if len(added) == 0 {
			return nil, nil
		}
		if !isValidConfigPath(dir) {
			return nil, fmt.Errorf("list config directory %s: invalid directory path: %s", dir, dir)
		}
		return added, nil
	}
	if err != nil {
		return nil, fmt.Errorf("access config directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("config path %s is not a directory", dir)
	}
	files, err := getDirectoryFilesRecursive(dir, maxDepth)
	if err != nil {
		return nil, fmt.Errorf("list config directory %s: %w", dir, err)
	}
	files = append(files, added...)
	slices.Sort(files)
	return files, nil
}

// overlayConfigFiles lists the new shipped files a preview has staged below
// dir, with the depth and name rules getDirectoryFilesRecursive applies.
func overlayConfigFiles(dir string, maxDepth int) []string {
	if maxDepth < 0 {
		return nil
	}
	candidates := configoverlay.Added(dir)
	if len(candidates) == 0 {
		return nil
	}
	filtered := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if strings.Count(rel, "/") > maxDepth {
			continue
		}
		filename := path.Base(rel)
		if !isYamlFile(filename) {
			continue
		}
		if !isValidFilename(filename) {
			log.Warn("Skipping file with invalid name", "file", filename)
			continue
		}
		filtered = append(filtered, rel)
	}
	slices.Sort(filtered)
	return filtered
}

// configFileExists reports whether filePath is on disk or is a new shipped file
// a preview has staged in memory.
func configFileExists(filePath string) (bool, error) {
	exists, err := fs.Exists(filePath)
	if err != nil || exists {
		return exists, err
	}
	if _, statErr := configoverlay.Stat(filePath); statErr == nil {
		return true, nil
	}
	return false, nil
}

func loadLegacyConfigDirectory(configDir string) (*viper.Viper, error) {
	v := viper.New()
	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(configDir, filename)
		exists, err := configFileExists(path)
		if err != nil {
			return nil, fmt.Errorf("check configuration %s: %w", path, err)
		}
		if !exists {
			continue
		}
		if isLegacyConfigFile(filename) {
			warnLegacyConfig(path)
		}
		fileViper, err := loadYamlFileToViper(path)
		if err != nil {
			return nil, err
		}
		written := writtenSettings(path)
		for key, value := range fileViper.AllSettings() {
			// Old init wrote shell/editor/languages preferences here rather than
			// installable shell definitions. Keep those preferences out of Shell.
			if filename == "environment.yaml" && key == "shell" {
				if _, preference := value.(string); preference {
					continue
				}
			}
			// Viper splits dotted keys and lowercases them, so plugin blocks
			// and git settings are read with yaml.v3 instead.
			if key == "plugins" || key == "git" {
				continue
			}
			if original, ok := valueOf(written, key); ok {
				value = withWrittenAliases(value, original)
			}
			v.Set(key, value)
		}
	}
	return v, nil
}

// loadTierPluginsConfig decodes the top-level `plugins` mapping with yaml.v3
// from every YAML file a tier loads, in CrossPlatformFiles order, so setting
// keys reach their plugin as written: a dotted key such as `python.compile`
// stays one key and keeps its case. Plugin names are lowercased, as Viper
// did, because plugins are looked up by their lowercase names.
func loadTierPluginsConfig(configDir string) (map[string]any, error) {
	var plugins map[string]any
	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(configDir, filename)
		exists, err := configFileExists(path)
		if err != nil {
			return nil, fmt.Errorf("check configuration %s: %w", path, err)
		}
		if !exists {
			continue
		}
		data, err := readConfigYAML(path)
		if err != nil {
			return nil, fmt.Errorf("load configuration %s: %w", path, err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("decode configuration %s: %w", path, err)
		}
		// Decoding the root as a map lets yaml.v3 apply merge-key precedence.
		var root map[string]yaml.Node
		if err := doc.Decode(&root); err != nil {
			continue
		}
		// Sorted keys put `plugins` after other spellings such as `Plugins`,
		// so the same section is chosen on every run.
		var sectionNode *yaml.Node
		for _, key := range slices.Sorted(maps.Keys(root)) {
			if strings.EqualFold(strings.TrimSpace(key), "plugins") {
				node := root[key]
				sectionNode = &node
			}
		}
		if sectionNode == nil {
			continue
		}
		// sectionNode shares its children with doc. Walking all of doc also covers
		// anchors defined outside the section.
		stringifyMappingKeys(&doc)
		var section map[string]any
		if err := sectionNode.Decode(&section); err != nil {
			return nil, fmt.Errorf("decode plugins (%s): %w", path, err)
		}
		named := make(map[string]any, len(section))
		for name, block := range section {
			if block = pruneEmpty(block); block != nil {
				named[strings.ToLower(name)] = block
			}
		}
		merged, _ := mergePluginSections(plugins, named).(map[string]any)
		plugins = merged
	}
	return plugins, nil
}

// stringifyMappingKeys marks every non-string scalar mapping key in node as
// !!str so yaml.v3 decodes mappings as map[string]any (JSON-encodable) without
// resolving keys and losing their source spelling.
func stringifyMappingKeys(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if key != nil && key.Kind == yaml.ScalarNode {
				if tag := key.ShortTag(); tag != "!!str" && tag != "!!merge" {
					copied := *key
					copied.Tag = "!!str"
					node.Content[i] = &copied
				}
			}
		}
	}
	for _, child := range node.Content {
		stringifyMappingKeys(child)
	}
}

// pruneEmpty leaves out a null value or an empty mapping, as Viper did, so it
// does not override what a lower tier set. Lists are kept as written. It
// returns nil for a value to leave out.
func pruneEmpty(value any) any {
	typed, ok := value.(map[string]any)
	if !ok {
		return value
	}
	out := make(map[string]any, len(typed))
	for key, item := range typed {
		if item = pruneEmpty(item); item != nil {
			out[key] = item
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// pluginBlocks converts a merged `plugins:` section into the shape
// CrossPlatformSettings keeps: one settings map per plugin.
func pluginBlocks(section map[string]any) (map[string]map[string]any, error) {
	if len(section) == 0 {
		return nil, nil
	}
	blocks := make(map[string]map[string]any, len(section))
	for name, block := range section {
		switch typed := block.(type) {
		case nil:
			blocks[name] = nil
		case map[string]any:
			blocks[name] = typed
		default:
			return nil, fmt.Errorf("plugins.%s must be a mapping of settings, got %T", name, block)
		}
	}
	return blocks, nil
}

// mergePluginSections merges a higher tier's `plugins:` section into the one
// read so far. Blocks for different plugins all survive, and for one plugin
// the higher tier overrides only the settings it states.
func mergePluginSections(lower, higher any) any {
	incoming, ok := higher.(map[string]any)
	if !ok {
		return higher
	}
	existing, _ := lower.(map[string]any)
	merged := make(map[string]any, len(existing)+len(incoming))
	for plugin, block := range existing {
		merged[plugin] = block
	}
	for plugin, block := range incoming {
		lowerBlock, had := merged[plugin].(map[string]any)
		higherBlock, isBlock := block.(map[string]any)
		if !had || !isBlock {
			merged[plugin] = block
			continue
		}
		settings := make(map[string]any, len(lowerBlock)+len(higherBlock))
		for key, value := range lowerBlock {
			settings[key] = value
		}
		for key, value := range higherBlock {
			settings[key] = value
		}
		merged[plugin] = settings
	}
	return merged
}

func isLegacyConfigFile(filename string) bool {
	switch filename {
	case "dotfiles.yaml", "security.yaml", "agents.yaml", "plugins.yaml":
		return false
	default:
		return true
	}
}

func warnLegacyConfig(path string) {
	log.Warning("Deprecated configuration file %s; move its settings into the applications/, environments/, system/, or desktop/ directory", path)
}

func decodeLegacyInitApps(data []byte, path string) ([]types.CrossPlatformApp, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var root struct {
		Applications yaml.Node `yaml:"applications"`
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode application config %s: %w", path, err)
	}
	tierApps, err := decodeLegacyApplicationNode(&root.Applications)
	if err != nil {
		return nil, fmt.Errorf("decode application config %s: %w", path, err)
	}
	return tierApps, nil
}

func loadLegacyInitApplications(configDirs []string) ([]types.CrossPlatformApp, error) {
	var apps []types.CrossPlatformApp
	for _, configDir := range configDirs {
		path := filepath.Join(configDir, "applications.yaml")
		exists, err := configFileExists(path)
		if err != nil {
			return nil, fmt.Errorf("check application config %s: %w", path, err)
		}
		if !exists {
			continue
		}

		data, err := readConfigYAML(path)
		if err != nil {
			return nil, fmt.Errorf("load application config %s: %w", path, err)
		}
		tierApps, err := decodeLegacyInitApps(data, path)
		if err != nil {
			return nil, err
		}
		apps = mergeApplications(apps, tierApps)
	}
	return apps, nil
}

func decodeLegacyApplicationNode(node *yaml.Node) ([]types.CrossPlatformApp, error) {
	if node == nil {
		return nil, nil
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil, nil
		}
		return decodeLegacyApplicationNode(node.Content[0])
	}

	switch node.Kind {
	case yaml.SequenceNode:
		var apps []types.CrossPlatformApp
		for _, entry := range node.Content {
			if entry.Kind == yaml.ScalarNode {
				continue
			}
			app, err := decodeLegacyApplication(entry)
			if err != nil {
				return nil, err
			}
			if err := validateAppShellActions(app); err != nil {
				return nil, fmt.Errorf("invalid shell actions for %s: %w", app.Name, err)
			}
			apps = append(apps, app)
		}
		return apps, nil
	case yaml.MappingNode:
		var apps []types.CrossPlatformApp
		for i := 1; i < len(node.Content); i += 2 {
			categoryApps, err := decodeLegacyApplicationNode(node.Content[i])
			if err != nil {
				return nil, err
			}
			apps = append(apps, categoryApps...)
		}
		return apps, nil
	case 0:
		return nil, nil
	default:
		return nil, fmt.Errorf("applications must be a list or category map")
	}
}

func decodeLegacyApplication(node *yaml.Node) (types.CrossPlatformApp, error) {
	var app types.CrossPlatformApp
	if err := node.Decode(&app); err != nil {
		return types.CrossPlatformApp{}, err
	}
	return app, nil
}

// legacyProviderConfig keeps a record's structured provider section (a
// download provider's url and verification, say) and otherwise builds one
// from its flat packages and options.
func legacyProviderConfig(legacy types.AppConfig, pkgs []string, opts map[string]any) map[string]any {
	if len(legacy.ProviderConfig) > 0 {
		cfg := make(map[string]any, len(legacy.ProviderConfig))
		for k, v := range legacy.ProviderConfig {
			cfg[k] = v
		}
		return cfg
	}
	return types.ProviderConfig(pkgs, opts)
}

// CrossPlatformAppFromLegacy converts an AppConfig struct (for example from a
// template step or repository record) into a CrossPlatformApp.
func CrossPlatformAppFromLegacy(legacy types.AppConfig) types.CrossPlatformApp {
	opts := map[string]any{}
	var pkgs, flags []string
	if legacy.InstallMethod != "" {
		if req, err := types.ResolvePackageInstall(legacy.InstallMethod, legacy.InstallCommand, legacy.Packages, legacy.Options); err == nil {
			pkgs = req.Packages
			flags = req.Options
			if len(req.Command) > 0 {
				// Packages and flags can't carry the container's command.
				opts["command"] = legacy.InstallCommand
			}
		} else {
			pkgs = legacy.Packages
			flags = legacy.Options
			if len(pkgs) == 0 && legacy.InstallCommand != "" {
				opts["command"] = legacy.InstallCommand
			}
		}
	}
	if len(flags) > 0 {
		opts["flags"] = flags
	}
	if legacy.UninstallCommand != "" {
		opts["uninstall_command"] = legacy.UninstallCommand
	}
	if len(legacy.CleanupFiles) > 0 {
		opts["cleanup_files"] = legacy.CleanupFiles
	}

	var install []types.InstallOption
	if legacy.InstallMethod != "" {
		install = []types.InstallOption{{
			ID:           legacy.Channel,
			Provider:     legacy.InstallMethod,
			Scope:        legacy.InstallScope,
			SelfUpdating: legacy.SelfUpdating,
			Config:       legacyProviderConfig(legacy, pkgs, opts),
		}}
	}

	return types.CrossPlatformApp{
		Name:               legacy.Name,
		Description:        legacy.Description,
		Category:           legacy.Category,
		Default:            legacy.Default,
		DependsOn:          legacy.Dependencies,
		Conflicts:          legacy.Conflicts,
		ConfigFiles:        legacy.ConfigFiles,
		Themes:             legacy.Themes,
		Hooks:              types.Hooks{PreInstall: legacy.PreInstall, PostInstall: legacy.PostInstall},
		SystemRequirements: legacy.SystemRequirements,
		Install:            install,
	}
}

func mergeApplications(groups ...[]types.CrossPlatformApp) []types.CrossPlatformApp {
	var merged []types.CrossPlatformApp
	indices := make(map[string]int)
	for _, group := range groups {
		for _, app := range group {
			key := strings.ToLower(strings.TrimSpace(app.Name))
			if index, ok := indices[key]; ok {
				merged[index] = app
				continue
			}
			indices[key] = len(merged)
			merged = append(merged, app)
		}
	}
	return merged
}

func loadDirectorySettings(settings *CrossPlatformSettings, configDirs []string) error {
	for _, configDir := range configDirs {
		languages, err := loadEnvironmentAppDirectory(filepath.Join(configDir, "environments", "programming-languages"))
		if err != nil {
			return err
		}
		settings.ProgrammingLanguages = mergeApplications(settings.ProgrammingLanguages, languages)
		shellApps, err := loadEnvironmentAppDirectory(filepath.Join(configDir, "environments", "shell"))
		if err != nil {
			return err
		}
		settings.Shell = mergeApplications(settings.Shell, shellApps)

		if err := loadFontDirectory(settings, filepath.Join(configDir, "environments", "fonts")); err != nil {
			return err
		}
		if err := loadSystemDirectory(settings, filepath.Join(configDir, "system")); err != nil {
			return err
		}
		if err := loadDesktopDirectory(settings, filepath.Join(configDir, "desktop")); err != nil {
			return err
		}
	}
	return nil
}

func loadFontDirectory(settings *CrossPlatformSettings, dir string) error {
	files, err := configFilesIfPresent(dir, 1)
	if err != nil {
		return err
	}
	indices := make(map[string]int, len(settings.Fonts))
	for i, font := range settings.Fonts {
		indices[strings.ToLower(strings.TrimSpace(font.Name))] = i
	}
	for _, relativePath := range files {
		path := filepath.Join(dir, relativePath)
		fileViper, err := loadYamlFileToViper(path)
		if err != nil {
			return fmt.Errorf("load font config %s: %w", path, err)
		}
		var font types.Font
		if err := fileViper.Unmarshal(&font); err != nil {
			return fmt.Errorf("decode font config %s: %w", path, err)
		}
		key := strings.ToLower(strings.TrimSpace(font.Name))
		if index, ok := indices[key]; ok {
			settings.Fonts[index] = font
			continue
		}
		indices[key] = len(settings.Fonts)
		settings.Fonts = append(settings.Fonts, font)
	}
	return nil
}

func loadSystemDirectory(settings *CrossPlatformSettings, dir string) error {
	files, err := configFilesIfPresent(dir, 3)
	if err != nil {
		return err
	}
	for _, relativePath := range files {
		path := filepath.Join(dir, relativePath)
		if relativePath == "git.yaml" {
			gitConfigs, err := loadGitConfig(path)
			if err != nil {
				return err
			}
			settings.Dotfiles.Git = gitConfigs
			continue
		}
		fileViper, err := loadYamlFileToViper(path)
		if err != nil {
			return fmt.Errorf("load system config %s: %w", path, err)
		}
		switch relativePath {
		case "global.yaml":
			settings.Dotfiles.GlobalTheme = fileViper.GetString("global_theme")
		case "ssh.yaml":
			settings.Dotfiles.SSH = fileViper.AllSettings()
		case "terminal.yaml":
			settings.Dotfiles.Terminal = fileViper.AllSettings()
		}
	}
	return nil
}

// loadTierAgentsConfig decodes the top-level `agents` mapping with yaml.v3 from
// every YAML file a tier loads in CrossPlatformFiles order so map key case
// (such as env vars and HTTP headers) is preserved and an explicit empty
// mapping (`agents: {}`) clears lower tiers.
func loadTierAgentsConfig(configDir string) (AgentsConfig, bool, error) {
	var (
		resolved AgentsConfig
		found    bool
	)
	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(configDir, filename)
		exists, err := configFileExists(path)
		if err != nil {
			return AgentsConfig{}, false, fmt.Errorf("check configuration %s: %w", path, err)
		}
		if !exists {
			continue
		}
		cfg, ok, err := loadAgentsConfigFile(path)
		if err != nil {
			return AgentsConfig{}, false, err
		}
		if ok {
			resolved = cfg
			found = true
		}
	}
	return resolved, found, nil
}

func loadAgentsConfigFile(path string) (AgentsConfig, bool, error) {
	info, err := configoverlay.Stat(path)
	if os.IsNotExist(err) {
		return AgentsConfig{}, false, nil
	}
	if err != nil {
		return AgentsConfig{}, false, fmt.Errorf("inspect agents config %s: %w", path, err)
	}
	if info.IsDir() {
		return AgentsConfig{}, false, nil
	}
	if info.Size() > maxFileSize {
		return AgentsConfig{}, false, fmt.Errorf("agents config %s exceeds maximum size (%d bytes)", path, maxFileSize)
	}
	data, err := configoverlay.ReadFile(path)
	if err != nil {
		return AgentsConfig{}, false, fmt.Errorf("read agents config %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return AgentsConfig{}, false, fmt.Errorf("decode agents config %s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return AgentsConfig{}, false, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return AgentsConfig{}, false, nil
	}
	var (
		agentsNode *yaml.Node
		hasAgents  bool
	)
	for i := 0; i+1 < len(root.Content); i += 2 {
		if strings.EqualFold(root.Content[i].Value, "agents") {
			if hasAgents {
				return AgentsConfig{}, false, fmt.Errorf("decode agents config %s: line %d: %q is already defined in another case", path, root.Content[i].Line, root.Content[i].Value)
			}
			agentsNode = root.Content[i+1]
			hasAgents = true
		}
	}
	if !hasAgents {
		return AgentsConfig{}, false, nil
	}
	var cfg AgentsConfig
	agentsNode = lowerFieldKeys(agentsNode, reflect.TypeOf(cfg), map[typedNode]*yaml.Node{})
	if err := agentsNode.Decode(&cfg); err != nil {
		return AgentsConfig{}, false, fmt.Errorf("decode agents config %s: %w", path, err)
	}
	return cfg, true, nil
}

// typedNode is a YAML node read as a type. An anchor can be read as several.
type typedNode struct {
	node *yaml.Node
	t    reflect.Type
}

// lowerFieldKeys returns node, read as t, with keys that name a field in
// another case, such as Enabled, written as the field's own name. Keys of maps,
// such as environment variable and header names, keep their case. It copies
// nodes, because an alias can share one between a field and a map.
func lowerFieldKeys(node *yaml.Node, t reflect.Type, done map[typedNode]*yaml.Node) *yaml.Node {
	if copied := done[typedNode{node, t}]; copied != nil {
		return copied
	}
	copied := *node
	done[typedNode{node, t}] = &copied
	if node.Kind == yaml.AliasNode {
		copied.Alias = lowerFieldKeys(node.Alias, t, done)
		return &copied
	}
	copied.Content = slices.Clone(node.Content)
	content := copied.Content
	switch {
	case t.Kind() == reflect.Slice && node.Kind == yaml.SequenceNode:
		for i := range content {
			content[i] = lowerFieldKeys(content[i], t.Elem(), done)
		}
	case t.Kind() == reflect.Map && node.Kind == yaml.MappingNode:
		for i := 1; i < len(content); i += 2 {
			content[i] = lowerFieldKeys(content[i], t.Elem(), done)
		}
	case t.Kind() == reflect.Struct && node.Kind == yaml.SequenceNode:
		// A merge key (<<) can list several mappings.
		for i := range content {
			content[i] = lowerFieldKeys(content[i], t, done)
		}
	case t.Kind() == reflect.Struct && node.Kind == yaml.MappingNode:
		fields := schemaFields(t)
		for i := 0; i+1 < len(content); i += 2 {
			if content[i].Tag == "!!merge" {
				content[i+1] = lowerFieldKeys(content[i+1], t, done)
				continue
			}
			key := *content[i]
			if key.Kind == yaml.AliasNode {
				key = *key.Alias
			}
			if name := strings.ToLower(key.Value); fields[name] != nil {
				key.Value = name
				content[i], content[i+1] = &key, lowerFieldKeys(content[i+1], fields[name], done)
			}
		}
	}
	return &copied
}

type consolidatedAppPresence struct {
	terminal         bool
	terminalOptional bool
	desktop          bool
	desktopOptional  bool
	databases        bool
	languages        bool
	shell            bool
}

type consolidatedAppSections struct {
	present          consolidatedAppPresence
	terminal         TerminalApplicationsConfig
	terminalOptional TerminalOptionalConfig
	desktop          DesktopApplicationsConfig
	desktopOptional  DesktopOptionalConfig
	databases        DatabasesConfig
	languages        ProgrammingLanguagesConfig
	shell            ShellConfig
}

func (c *consolidatedAppSections) applyTier(tier CrossPlatformSettings, present consolidatedAppPresence) {
	if present.terminal {
		c.terminal = tier.Terminal
		c.present.terminal = true
	}
	if present.terminalOptional {
		c.terminalOptional = tier.TerminalOptional
		c.present.terminalOptional = true
	}
	if present.desktop {
		c.desktop = tier.Desktop
		c.present.desktop = true
	}
	if present.desktopOptional {
		c.desktopOptional = tier.DesktopOptional
		c.present.desktopOptional = true
	}
	if present.databases {
		c.databases = tier.Databases
		c.present.databases = true
	}
	if present.languages || tier.ProgrammingLanguages != nil {
		c.languages = tier.ProgrammingLanguages
		c.present.languages = true
	}
	if present.shell || tier.Shell != nil {
		c.shell = tier.Shell
		c.present.shell = true
	}
}

func (c *consolidatedAppSections) assignTo(settings *CrossPlatformSettings) {
	settings.Terminal = c.terminal
	settings.TerminalOptional = c.terminalOptional
	settings.Desktop = c.desktop
	settings.DesktopOptional = c.desktopOptional
	settings.Databases = c.databases
	if c.present.languages {
		settings.ProgrammingLanguages = c.languages
	} else {
		settings.ProgrammingLanguages = nil
	}
	if c.present.shell {
		settings.Shell = c.shell
	} else {
		settings.Shell = nil
	}
}

// loadTierConsolidatedApps decodes application sections from consolidated YAML
// files (terminal.yaml, desktop.yaml, databases.yaml, programming-languages.yaml,
// shell.yaml, etc.) with yaml.v3 so InstallOption.Config (mapstructure:"-") is
// preserved.
func loadTierConsolidatedApps(configDir string, target *CrossPlatformSettings) (consolidatedAppPresence, error) {
	var present consolidatedAppPresence
	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(configDir, filename)
		exists, err := configFileExists(path)
		if err != nil {
			return consolidatedAppPresence{}, fmt.Errorf("check configuration %s: %w", path, err)
		}
		if !exists {
			continue
		}
		data, err := readConfigYAML(path)
		if err != nil {
			return consolidatedAppPresence{}, fmt.Errorf("load configuration %s: %w", path, err)
		}
		if err := decodeConsolidatedAppsFile(data, path, target, &present); err != nil {
			return consolidatedAppPresence{}, err
		}
	}
	for _, app := range target.GetAllApps() {
		if err := validateAppShellActions(app); err != nil {
			return consolidatedAppPresence{}, fmt.Errorf("invalid shell actions for %s: %w", app.Name, err)
		}
	}
	return present, nil
}

func decodeConsolidatedAppsFile(data []byte, path string, target *CrossPlatformSettings, present *consolidatedAppPresence) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("decode configuration %s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	entries := rootMappingEntries(root)
	for i := 0; i+1 < len(entries); i += 2 {
		key := strings.ToLower(strings.TrimSpace(entries[i].Value))
		val := entries[i+1]
		if val.Kind == yaml.AliasNode && val.Alias != nil {
			val = val.Alias
		}
		// Viper ignored an empty mapping, so a later file's
		// `terminal_applications: {}` must not erase an earlier group.
		if val.Kind == yaml.MappingNode && len(val.Content) == 0 {
			continue
		}
		switch key {
		case "terminal_applications":
			var section TerminalApplicationsConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.Terminal = section
			present.terminal = true
		case "terminal_optional_applications":
			var section TerminalOptionalConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.TerminalOptional = section
			present.terminalOptional = true
		case "desktop_applications":
			var section DesktopApplicationsConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.Desktop = section
			present.desktop = true
		case "desktop_optional_applications":
			var section DesktopOptionalConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.DesktopOptional = section
			present.desktopOptional = true
		case "database_applications":
			var section DatabasesConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.Databases = section
			present.databases = true
		case "programming_languages":
			var section ProgrammingLanguagesConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.ProgrammingLanguages = section
			present.languages = true
		case "shell":
			// environment.yaml may contain a scalar shell preference string
			// (e.g. "shell: bash"); skip non-sequence values.
			if val.Kind != yaml.SequenceNode {
				continue
			}
			var section ShellConfig
			if err := val.Decode(&section); err != nil {
				return fmt.Errorf("decode %s (%s): %w", key, path, err)
			}
			target.Shell = section
			present.shell = true
		}
	}
	return nil
}

// loadTierGitConfig decodes the top-level `git` section with yaml.v3 from
// every YAML file a tier loads in CrossPlatformFiles order so Git setting key
// case, subsection case, and scalar YAML text survive without Viper/mapstructure
// lowercasing or weak coercion.
func loadTierGitConfig(configDir string) ([]types.GitConfig, bool, error) {
	var (
		resolved []types.GitConfig
		found    bool
	)
	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(configDir, filename)
		exists, err := configFileExists(path)
		if err != nil {
			return nil, false, fmt.Errorf("check configuration %s: %w", path, err)
		}
		if !exists {
			continue
		}
		configs, ok, err := loadGitConfigFromRootFile(path)
		if err != nil {
			return nil, false, err
		}
		if ok {
			resolved = configs
			found = true
		}
	}
	return resolved, found, nil
}

func loadGitConfigFromRootFile(path string) ([]types.GitConfig, bool, error) {
	data, err := readConfigYAML(path)
	if err != nil {
		return nil, false, fmt.Errorf("read Git config %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, false, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, fmt.Errorf("decode Git config %s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, false, nil
	}
	root := doc.Content[0]
	for root.Kind == yaml.AliasNode && root.Alias != nil {
		root = root.Alias
	}
	if root.Kind != yaml.MappingNode {
		return nil, false, nil
	}
	// Decoding into a map applies YAML merge precedence.
	var entries map[string]yaml.Node
	if err := root.Decode(&entries); err != nil {
		return nil, false, fmt.Errorf("decode Git config %s: %w", path, err)
	}
	var gitNode *yaml.Node
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if strings.EqualFold(strings.TrimSpace(key), "git") {
			// As in Viper, "Git" wins over "git" when a file has both.
			node := entries[key]
			gitNode = &node
			break
		}
	}
	if gitNode == nil {
		return nil, false, nil
	}
	configs, err := decodeGitConfigNode(gitNode, path, false)
	if err != nil {
		return nil, false, err
	}
	return configs, true, nil
}

func loadGitConfig(path string) ([]types.GitConfig, error) {
	info, err := configoverlay.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect Git config %s: %w", path, err)
	}
	if info.Size() > maxFileSize {
		return nil, fmt.Errorf("git config %s exceeds maximum size (%d bytes)", path, maxFileSize)
	}
	data, err := configoverlay.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Git config %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode Git config %s: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return []types.GitConfig{{}}, nil
	}
	return decodeGitConfigNode(doc.Content[0], path, true)
}

func decodeGitConfigNode(node *yaml.Node, path string, emptyNullIsObject bool) ([]types.GitConfig, error) {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	switch node.Kind {
	case yaml.SequenceNode:
		configs := make([]types.GitConfig, 0, len(node.Content))
		if err := node.Decode(&configs); err != nil {
			return nil, fmt.Errorf("decode Git config %s: %w", path, err)
		}
		return configs, nil
	case yaml.MappingNode:
		var git types.GitConfig
		if err := node.Decode(&git); err != nil {
			return nil, fmt.Errorf("decode Git config %s: %w", path, err)
		}
		return []types.GitConfig{git}, nil
	case yaml.ScalarNode:
		if node.ShortTag() == "!!null" {
			if emptyNullIsObject {
				return []types.GitConfig{{}}, nil
			}
			return []types.GitConfig{}, nil
		}
	}
	return nil, fmt.Errorf("decode Git config %s: expected an object or list", path)
}

func loadDesktopDirectory(settings *CrossPlatformSettings, dir string) error {
	files, err := configFilesIfPresent(dir, 4)
	if err != nil {
		return err
	}
	for _, relativePath := range files {
		parts := strings.Split(filepath.ToSlash(relativePath), "/")
		if len(parts) < 2 {
			continue
		}
		path := filepath.Join(dir, relativePath)
		fileViper, err := loadYamlFileToViper(path)
		if err != nil {
			return fmt.Errorf("load desktop config %s: %w", path, err)
		}
		var desktop DesktopEnvConfig
		if err := fileViper.Unmarshal(&desktop); err != nil {
			return fmt.Errorf("decode desktop config %s: %w", path, err)
		}
		switch strings.ToLower(parts[0]) {
		case "gnome":
			mergeDesktopEnvConfig(&settings.DesktopEnvironments.GNOME, desktop)
		case "kde":
			mergeDesktopEnvConfig(&settings.DesktopEnvironments.KDE, desktop)
		case "macos":
			mergeDesktopEnvConfig(&settings.DesktopEnvironments.MacOS, desktop)
		case "windows":
			mergeDesktopEnvConfig(&settings.DesktopEnvironments.Windows, desktop)
		}
	}
	return nil
}

func mergeDesktopEnvConfig(current *DesktopEnvConfig, override DesktopEnvConfig) {
	if override.Platforms != nil {
		current.Platforms = override.Platforms
	}
	if override.Themes != nil {
		current.Themes = override.Themes
	}
	if override.Settings != nil {
		current.Settings = override.Settings
	}
	if override.Extensions != nil {
		current.Extensions = override.Extensions
	}
	if override.Dock != nil {
		current.Dock = override.Dock
	}
}

// rootMappingEntries returns a mapping's key/value nodes with YAML merge keys
// (`<<`) expanded in place, merged entries first, so the file's own keys, which
// follow them, take precedence as they did when Viper decoded the file.
func rootMappingEntries(node *yaml.Node) []*yaml.Node {
	var merged, own []*yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Tag != "!!merge" {
			own = append(own, key, val)
			continue
		}
		targets := []*yaml.Node{val}
		if val.Kind == yaml.SequenceNode {
			targets = val.Content
		}
		for _, target := range targets {
			if target.Kind == yaml.AliasNode && target.Alias != nil {
				target = target.Alias
			}
			if target.Kind == yaml.MappingNode {
				merged = append(merged, rootMappingEntries(target)...)
			}
		}
	}
	return append(merged, own...)
}
