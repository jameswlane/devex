package config

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// MergeApplications merges application slices in precedence order (later groups
// override earlier ones by case-insensitive application name).
func MergeApplications(groups ...[]types.CrossPlatformApp) []types.CrossPlatformApp {
	return mergeApplications(groups...)
}

// TierApplications caches the applications loaded from a single configuration
// tier (consolidated root files, legacy applications.yaml, applications/, and
// environments/{programming-languages,shell}/) so callers can evaluate deltas
// without re-reading unchanged files from disk.
type TierApplications struct {
	dir        string
	rootFiles  map[string][]byte
	root       CrossPlatformSettings
	legacyApps []types.CrossPlatformApp
	appFiles   map[string]types.CrossPlatformApp
	langFiles  map[string]types.CrossPlatformApp
	shellFiles map[string]types.CrossPlatformApp
	merged     []types.CrossPlatformApp
}

// LoadTierApplications loads all applications from one configuration tier using
// the same decoders as loadConfigDirs.
func LoadTierApplications(dir string) (*TierApplications, error) {
	t := &TierApplications{
		dir:        dir,
		rootFiles:  make(map[string][]byte),
		appFiles:   make(map[string]types.CrossPlatformApp),
		langFiles:  make(map[string]types.CrossPlatformApp),
		shellFiles: make(map[string]types.CrossPlatformApp),
	}
	if dir == "" {
		return t, nil
	}

	for _, filename := range CrossPlatformFiles {
		path := filepath.Join(dir, filename)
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
		t.rootFiles[filename] = data
	}

	var err error
	t.root, t.legacyApps, err = decodeRootAppFiles(dir, t.rootFiles)
	if err != nil {
		return nil, err
	}
	if err := loadSingleAppMap(filepath.Join(dir, "applications"), 4, "application", t.appFiles); err != nil {
		return nil, err
	}
	if err := loadSingleAppMap(filepath.Join(dir, "environments", "programming-languages"), 1, "environment", t.langFiles); err != nil {
		return nil, err
	}
	if err := loadSingleAppMap(filepath.Join(dir, "environments", "shell"), 1, "environment", t.shellFiles); err != nil {
		return nil, err
	}
	t.merged = mergeTierParts(t.root, t.legacyApps, t.appFiles, t.langFiles, t.shellFiles)
	return t, nil
}

// Apps returns the cached applications loaded from this tier.
func (t *TierApplications) Apps() []types.CrossPlatformApp {
	if t == nil {
		return nil
	}
	return t.merged
}

// AppsWithOverrides returns the tier's applications after applying file-level
// overrides keyed by slash-separated paths relative to the tier directory. A
// nil slice deletes the file; a non-nil slice replaces or adds it.
func (t *TierApplications) AppsWithOverrides(overrides map[string][]byte) ([]types.CrossPlatformApp, error) {
	if len(overrides) == 0 {
		return t.Apps(), nil
	}

	root, legacyApps := t.root, t.legacyApps
	var rootFiles map[string][]byte
	appFiles, langFiles, shellFiles := t.appFiles, t.langFiles, t.shellFiles
	var clonedApp, clonedLang, clonedShell bool

	for rel, data := range overrides {
		slash := filepath.ToSlash(rel)
		switch {
		case !strings.Contains(slash, "/"):
			if slices.Contains(CrossPlatformFiles, slash) {
				if rootFiles == nil {
					rootFiles = maps.Clone(t.rootFiles)
				}
				if data == nil {
					delete(rootFiles, slash)
				} else {
					rootFiles[slash] = data
				}
			}
		case strings.HasPrefix(slash, "applications/"):
			sub := strings.TrimPrefix(slash, "applications/")
			if err := applySingleAppOverride(&appFiles, &clonedApp, sub, filepath.Join(t.dir, filepath.FromSlash(slash)), "application", data, 4); err != nil {
				return nil, err
			}
		case strings.HasPrefix(slash, "environments/programming-languages/"):
			sub := strings.TrimPrefix(slash, "environments/programming-languages/")
			if err := applySingleAppOverride(&langFiles, &clonedLang, sub, filepath.Join(t.dir, filepath.FromSlash(slash)), "environment", data, 1); err != nil {
				return nil, err
			}
		case strings.HasPrefix(slash, "environments/shell/"):
			sub := strings.TrimPrefix(slash, "environments/shell/")
			if err := applySingleAppOverride(&shellFiles, &clonedShell, sub, filepath.Join(t.dir, filepath.FromSlash(slash)), "environment", data, 1); err != nil {
				return nil, err
			}
		}
	}

	if rootFiles != nil {
		var err error
		root, legacyApps, err = decodeRootAppFiles(t.dir, rootFiles)
		if err != nil {
			return nil, err
		}
	}
	return mergeTierParts(root, legacyApps, appFiles, langFiles, shellFiles), nil
}

// LoadTierApplicationsFromSnapshot decodes a tier directly from an in-memory
// map of slash-separated relative paths to YAML bytes.
func LoadTierApplicationsFromSnapshot(dir string, files map[string][]byte) ([]types.CrossPlatformApp, error) {
	empty := &TierApplications{
		dir:        dir,
		rootFiles:  map[string][]byte{},
		appFiles:   map[string]types.CrossPlatformApp{},
		langFiles:  map[string]types.CrossPlatformApp{},
		shellFiles: map[string]types.CrossPlatformApp{},
	}
	return empty.AppsWithOverrides(files)
}

// IsTierAppPath reports whether a slash-separated path relative to a tier root
// can define applications (consolidated root file, applications/, or
// environments/{programming-languages,shell}/), there or in a machine's folder.
func IsTierAppPath(rel string) bool {
	slash := filepath.ToSlash(rel)
	if _, inMachine, ok := SplitMachinePath(slash); ok {
		slash = inMachine
	}
	if !isYamlFile(slash) {
		return false
	}
	if !strings.Contains(slash, "/") {
		return slices.Contains(CrossPlatformFiles, slash)
	}
	return strings.HasPrefix(slash, "applications/") ||
		strings.HasPrefix(slash, "environments/")
}

func decodeRootAppFiles(dir string, rootFiles map[string][]byte) (tierSettings CrossPlatformSettings, legacy []types.CrossPlatformApp, err error) {
	var present consolidatedAppPresence
	for _, filename := range CrossPlatformFiles {
		data, ok := rootFiles[filename]
		if !ok {
			continue
		}
		path := filepath.Join(dir, filename)
		if err := decodeConsolidatedAppsFile(data, path, &tierSettings, &present); err != nil {
			return tierSettings, nil, err
		}
	}
	for _, app := range tierSettings.GetAllApps() {
		if err := validateAppShellActions(app); err != nil {
			return tierSettings, nil, fmt.Errorf("invalid shell actions for %s: %w", app.Name, err)
		}
	}
	if data, ok := rootFiles["applications.yaml"]; ok {
		legacy, err = decodeLegacyInitApps(data, filepath.Join(dir, "applications.yaml"))
		if err != nil {
			return tierSettings, nil, err
		}
	}
	return tierSettings, legacy, nil
}

func loadSingleAppMap(dir string, maxDepth int, kind string, dst map[string]types.CrossPlatformApp) error {
	files, err := configFilesIfPresent(dir, maxDepth)
	if err != nil {
		return err
	}
	for _, rel := range files {
		path := filepath.Join(dir, rel)
		data, err := readConfigYAML(path)
		if err != nil {
			return fmt.Errorf("load %s config %s: %w", kind, path, err)
		}
		app, err := decodeSingleApp(data, path, kind)
		if err != nil {
			return err
		}
		dst[filepath.ToSlash(rel)] = app
	}
	return nil
}

func applySingleAppOverride(target *map[string]types.CrossPlatformApp, cloned *bool, sub, path, kind string, data []byte, maxDepth int) error {
	if !isYamlFile(sub) || strings.Count(sub, "/") > maxDepth {
		return nil
	}
	if data == nil {
		if _, exists := (*target)[sub]; !exists {
			return nil
		}
		if !*cloned {
			*target = maps.Clone(*target)
			*cloned = true
		}
		delete(*target, sub)
		return nil
	}
	app, err := decodeSingleApp(data, path, kind)
	if err != nil {
		return err
	}
	if !*cloned {
		*target = maps.Clone(*target)
		*cloned = true
	}
	(*target)[sub] = app
	return nil
}

func sortedMapApps(m map[string]types.CrossPlatformApp) []types.CrossPlatformApp {
	if len(m) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(m))
	apps := make([]types.CrossPlatformApp, 0, len(keys))
	for _, k := range keys {
		apps = append(apps, m[k])
	}
	return apps
}

// mergeTierParts keeps the order of LoadCrossPlatformSettings: the environment
// files join their own section first, so a shell entry still wins over a
// language file with the same name.
func mergeTierParts(root CrossPlatformSettings, legacyApps []types.CrossPlatformApp, appFiles, langFiles, shellFiles map[string]types.CrossPlatformApp) []types.CrossPlatformApp {
	root.ProgrammingLanguages = mergeApplications(root.ProgrammingLanguages, sortedMapApps(langFiles))
	root.Shell = mergeApplications(root.Shell, sortedMapApps(shellFiles))
	return mergeApplications(
		root.GetAllApps(),
		legacyApps,
		sortedMapApps(appFiles),
	)
}
