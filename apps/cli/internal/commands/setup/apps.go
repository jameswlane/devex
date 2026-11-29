package setup

import (
	"fmt"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/viper"
)

// buildAppList converts user selections into a list of CrossPlatformApp objects ready for installation
func (m *SetupModel) buildAppList() []types.CrossPlatformApp {
	return planApps(m.installPlan())
}

// getDefaultApps returns all apps marked as default in configuration
func (m *SetupModel) getDefaultApps() []types.CrossPlatformApp {
	allApps := m.settings.GetAllApps()
	var defaultApps []types.CrossPlatformApp

	for _, app := range allApps {
		// Only offer defaults that can install on this platform.
		if app.Default && (m.system.detectedPlatform.OS == "" || isCompatibleWithPlatform(app, m.system.detectedPlatform)) {
			defaultApps = append(defaultApps, app)
		}
	}

	return defaultApps
}

func configuredDefaultExclusions(settings config.CrossPlatformSettings, detectedPlatform platform.DetectionResult) (map[string]bool, error) {
	model := &SetupModel{
		settings: settings,
		system:   SystemInfo{detectedPlatform: detectedPlatform},
	}
	defaultApps := model.getDefaultApps()
	validNames := make([]string, 0, len(defaultApps))
	canonicalNames := make(map[string]string, len(defaultApps))
	for _, app := range defaultApps {
		validNames = append(validNames, app.Name)
		canonicalNames[strings.ToLower(app.Name)] = app.Name
	}
	sort.Strings(validNames)

	names := viper.GetStringSlice("setup.skip_defaults")
	if raw, ok := viper.Get("setup.skip_defaults").(string); ok {
		names = strings.Split(raw, ",")
	}
	excluded := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		canonical, ok := canonicalNames[strings.ToLower(name)]
		if !ok {
			valid := strings.Join(validNames, ", ")
			if valid == "" {
				valid = "none"
			}
			return nil, fmt.Errorf("unknown default tool %q in --skip-default/setup.skip_defaults; valid default names on this platform: %s", name, valid)
		}
		excluded[canonical] = true
	}
	return excluded, nil
}

// ValidateDefaultExclusions validates configured names before the TUI starts.
func ValidateDefaultExclusions(settings config.CrossPlatformSettings, detectedPlatform platform.DetectionResult) error {
	_, err := configuredDefaultExclusions(settings, detectedPlatform)
	return err
}

// getLanguageApps returns the catalog entries of the selected languages, each
// after the languages it lists in its dependencies. Each entry says how the
// language installs; other dependencies are prerequisites (planDependencies).
func (m *SetupModel) getLanguageApps() []types.CrossPlatformApp {
	entries := make(map[string]types.CrossPlatformApp)
	for _, language := range m.languageEntries() {
		key := dependencyKey(language.Name)
		if _, seen := entries[key]; !seen {
			entries[key] = language
		}
	}

	var apps []types.CrossPlatformApp
	seen := make(map[string]bool)
	var addLanguage func(string)
	addLanguage = func(name string) {
		key := dependencyKey(name)
		language, ok := entries[key]
		if !ok || seen[key] {
			return
		}
		seen[key] = true
		for _, dependency := range m.platformConfig(language).Dependencies {
			addLanguage(dependency)
		}
		apps = append(apps, language)
	}
	for _, language := range m.getSelectedLanguages() {
		name := catalogName(m.system.languageNames, language)
		if _, ok := entries[dependencyKey(name)]; !ok {
			log.Warn("No configuration for the selected language; skipping it", "language", language)
			continue
		}
		addLanguage(name)
	}
	return apps
}

// getDesktopAppByName finds a desktop app by name from the configuration
func (m *SetupModel) getDesktopAppByName(name string) *types.CrossPlatformApp {
	allApps := m.settings.GetAllApps()
	for _, app := range allApps {
		if app.Name == name {
			return &app
		}
	}
	return nil
}

func getAvailableDesktopApps(settings config.CrossPlatformSettings, detectedPlatform platform.DetectionResult) []types.CrossPlatformApp {
	var desktopApps []types.CrossPlatformApp
	for _, app := range settings.GetAllApps() {
		if !app.Default && isDesktopApp(app) && isCompatibleWithPlatform(app, detectedPlatform) && isCompatibleWithDesktopEnvironment(app, detectedPlatform) {
			desktopApps = append(desktopApps, app)
		}
	}

	sort.SliceStable(desktopApps, func(i, j int) bool {
		leftCategory := strings.ToLower(desktopAppCategory(desktopApps[i]))
		rightCategory := strings.ToLower(desktopAppCategory(desktopApps[j]))
		if leftCategory != rightCategory {
			return leftCategory < rightCategory
		}
		leftName := strings.ToLower(desktopApps[i].Name)
		rightName := strings.ToLower(desktopApps[j].Name)
		if leftName != rightName {
			return leftName < rightName
		}
		return desktopApps[i].Name < desktopApps[j].Name
	})
	return desktopApps
}

func (m *SetupModel) getAvailableDesktopApps() []string {
	availableApps := getAvailableDesktopApps(m.settings, m.system.detectedPlatform)
	desktopApps := make([]string, 0, len(availableApps))
	for _, app := range availableApps {
		desktopApps = append(desktopApps, app.Name)
	}
	return desktopApps
}

func (m *SetupModel) desktopAppEntries() []types.CrossPlatformApp {
	apps := append([]types.CrossPlatformApp(nil), m.system.desktopAppDetails...)
	if len(apps) == 0 {
		apps = make([]types.CrossPlatformApp, 0, len(m.system.desktopApps))
		for _, name := range m.system.desktopApps {
			apps = append(apps, types.CrossPlatformApp{Name: name, Category: "Other"})
		}
	}
	sort.SliceStable(apps, func(i, j int) bool {
		leftCategory := strings.ToLower(desktopAppCategory(apps[i]))
		rightCategory := strings.ToLower(desktopAppCategory(apps[j]))
		if leftCategory != rightCategory {
			return leftCategory < rightCategory
		}
		leftName := strings.ToLower(apps[i].Name)
		rightName := strings.ToLower(apps[j].Name)
		if leftName != rightName {
			return leftName < rightName
		}
		return apps[i].Name < apps[j].Name
	})
	return apps
}

func desktopAppCategory(app types.CrossPlatformApp) string {
	if strings.TrimSpace(app.Category) == "" {
		return "Other"
	}
	return app.Category
}

// isDesktopApp determines if an app is a desktop/GUI application
func isDesktopApp(app types.CrossPlatformApp) bool {
	desktopCategories := []string{
		"Text Editors", "IDEs", "Browsers", "Communication",
		"Media", "Graphics", "Productivity", "Utility", "Optional Apps",
		"Terminal Emulators",
	}

	for _, category := range desktopCategories {
		if app.Category == category {
			return true
		}
	}

	desktopApps := []string{
		"Visual Studio Code", "IntelliJ IDEA", "Firefox", "Chrome",
		"Discord", "Slack", "VLC", "GIMP", "Typora", "Ulauncher",
	}
	for _, desktopApp := range desktopApps {
		if app.Name == desktopApp {
			return true
		}
	}
	return false
}

func hasInstallTarget(cfg types.OSConfig) bool {
	return cfg.InstallMethod != "" && (cfg.InstallCommand != "" || cfg.DownloadURL != "" || len(cfg.Packages) > 0 || cfg.IsHookDrivenCurlpipe())
}

func isCompatibleWithPlatform(app types.CrossPlatformApp, detectedPlatform platform.DetectionResult) bool {
	arch := detectedPlatform.Architecture
	if arch == "" {
		arch = types.CatalogArch()
	}
	if hasInstallTarget(app.AllPlatforms) {
		return detectedPlatform.OS != "linux" || app.AllPlatforms.IsArchitectureSupported(arch)
	}
	switch detectedPlatform.OS {
	case "linux":
		cfg := app.LinuxConfigForPlatform(detectedPlatform)
		return hasInstallTarget(cfg) && cfg.IsArchitectureSupported(arch)
	case "darwin":
		return hasInstallTarget(app.MacOS)
	case "windows":
		return hasInstallTarget(app.Windows)
	default:
		return false
	}
}

func isCompatibleWithDesktopEnvironment(app types.CrossPlatformApp, detectedPlatform platform.DetectionResult) bool {
	if detectedPlatform.OS != "linux" {
		return true
	}
	if app.RequiresGraphicalDesktop() {
		if detectedPlatform.DesktopEnv == "none" || detectedPlatform.DesktopEnv == "headless" {
			return false
		}
		if detectedPlatform.DesktopEnv != "" && detectedPlatform.DesktopEnv != "unknown" {
			return true
		}
		return platform.HasGraphicalDesktop()
	}
	if detectedPlatform.DesktopEnv == "unknown" || detectedPlatform.DesktopEnv == "" {
		return true
	}
	return app.IsCompatibleWithDesktopEnvironment(detectedPlatform.DesktopEnv)
}

// isCompatibleWithDesktopEnvironment checks if an app is compatible with the detected desktop environment
func (m *SetupModel) isCompatibleWithDesktopEnvironment(app types.CrossPlatformApp) bool {
	return isCompatibleWithDesktopEnvironment(app, m.system.detectedPlatform)
}

// getSelectedLanguages returns the list of selected programming languages
func (m *SetupModel) getSelectedLanguages() []string {
	var selected []string
	for i, lang := range m.system.languages {
		if m.selections.selectedLangs[i] {
			selected = append(selected, lang)
		}
	}
	return selected
}

// getSelectedDesktopApps returns the list of selected desktop applications
func (m *SetupModel) getSelectedDesktopApps() []string {
	var selected []string
	for _, app := range m.desktopAppEntries() {
		if m.selections.selectedDesktopApps[app.Name] {
			selected = append(selected, app.Name)
		}
	}
	return selected
}

// getSelectedDatabases returns the list of selected databases
func (m *SetupModel) getSelectedDatabases() []string {
	var selected []string
	for i, db := range m.system.databases {
		if m.selections.selectedDBs[i] {
			selected = append(selected, db)
		}
	}
	return selected
}
