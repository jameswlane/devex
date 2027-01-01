package config

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Removed legacy Settings struct - no longer needed without backward compatibility

// CrossPlatformSettings represents the new configuration structure
type CrossPlatformSettings struct {
	Catalog *catalog.Result `mapstructure:"-"`
	// ApplicationOverrides contains the merged runtime application catalog.
	ApplicationOverrides []types.CrossPlatformApp   `mapstructure:"-"`
	DebugMode            bool                       `mapstructure:"debug_mode"`
	HomeDir              string                     `mapstructure:"home_dir"`
	Verbose              bool                       `mapstructure:"verbose"`
	Config               map[string]any             `mapstructure:"config"`
	Terminal             TerminalApplicationsConfig `mapstructure:"terminal_applications"`
	TerminalOptional     TerminalOptionalConfig     `mapstructure:"terminal_optional_applications"`
	Desktop              DesktopApplicationsConfig  `mapstructure:"desktop_applications"`
	DesktopOptional      DesktopOptionalConfig      `mapstructure:"desktop_optional_applications"`
	Databases            DatabasesConfig            `mapstructure:"database_applications"`
	ProgrammingLanguages ProgrammingLanguagesConfig `mapstructure:"programming_languages"`
	Fonts                FontsConfig                `mapstructure:"fonts"`
	Shell                ShellConfig                `mapstructure:"shell"`
	Dotfiles             DotfilesConfig             `mapstructure:",squash"`
	DesktopEnvironments  DesktopEnvironmentsConfig  `mapstructure:",inline"`
	Security             SecurityConfigField        `mapstructure:"security"`
	Agents               AgentsConfig               `mapstructure:"agents"`
	// Plugins holds the plugin-wide settings blocks under `plugins:`, keyed
	// by plugin name. Each block belongs to its plugin: the CLI validates it
	// against that plugin's settings schema and sends it in every request,
	// without knowing any of its fields.
	// An empty section is left out of a run fingerprint, so a run started
	// without any plugin settings still resumes.
	Plugins map[string]map[string]any `mapstructure:"plugins" json:",omitempty"`
	// PluginSchemas, when set, validates the sections plugins own against
	// the schemas those plugins publish. It is nil while configuration is
	// loaded, because loading must not depend on the plugin system.
	// It is a runtime object, never configuration, so it stays out of every
	// serialization, including the fingerprint a run is resumed by.
	PluginSchemas PluginSchemaChecker `mapstructure:"-" json:"-"`
	// ResolvedSecurity, when set, is the effective command-security policy
	// resolved for a confirmed install. It is used instead of resolving the
	// embedded settings or reading security.yaml again.
	ResolvedSecurity *security.SecurityConfig `mapstructure:"-"`
}

// DesktopApplicationsConfig represents desktop application configuration
type DesktopApplicationsConfig struct {
	Productivity []types.CrossPlatformApp `mapstructure:"productivity" yaml:"productivity,omitempty"`
}

// DesktopEnvConfig represents configuration for a specific desktop environment
type DesktopEnvConfig struct {
	Platforms  []string               `mapstructure:"platforms"`
	Themes     []types.Theme          `mapstructure:"themes"`
	Settings   []types.GnomeSetting   `mapstructure:"settings"`
	Extensions []types.GnomeExtension `mapstructure:"extensions"`
	Dock       []types.DockItem       `mapstructure:"dock"`
}

// TerminalApplicationsConfig represents terminal application configuration
type TerminalApplicationsConfig struct {
	Development  []types.CrossPlatformApp `mapstructure:"development" yaml:"development,omitempty"`
	Utilities    []types.CrossPlatformApp `mapstructure:"utilities" yaml:"utilities,omitempty"`
	Dependencies []types.CrossPlatformApp `mapstructure:"dependencies" yaml:"dependencies,omitempty"`
}

// TerminalOptionalConfig represents optional terminal application configuration
type TerminalOptionalConfig struct {
	Development       []types.CrossPlatformApp `mapstructure:"development" yaml:"development,omitempty"`
	Utilities         []types.CrossPlatformApp `mapstructure:"utilities" yaml:"utilities,omitempty"`
	SystemMonitoring  []types.CrossPlatformApp `mapstructure:"system_monitoring" yaml:"system_monitoring,omitempty"`
	TerminalEmulators []types.CrossPlatformApp `mapstructure:"terminal_emulators" yaml:"terminal_emulators,omitempty"`
}

// DesktopOptionalConfig represents optional desktop application configuration
type DesktopOptionalConfig struct {
	Communication []types.CrossPlatformApp `mapstructure:"communication" yaml:"communication,omitempty"`
	Productivity  []types.CrossPlatformApp `mapstructure:"productivity" yaml:"productivity,omitempty"`
	System        []types.CrossPlatformApp `mapstructure:"system" yaml:"system,omitempty"`
	Browsers      []types.CrossPlatformApp `mapstructure:"browsers" yaml:"browsers,omitempty"`
	Utilities     []types.CrossPlatformApp `mapstructure:"utilities" yaml:"utilities,omitempty"`
}

// DatabasesConfig represents database configuration
type DatabasesConfig struct {
	Servers   []types.CrossPlatformApp `mapstructure:"servers" yaml:"servers,omitempty"`
	Tools     []types.CrossPlatformApp `mapstructure:"tools" yaml:"tools,omitempty"`
	Libraries []types.CrossPlatformApp `mapstructure:"libraries" yaml:"libraries,omitempty"`
}

// ProgrammingLanguagesConfig represents programming language configuration
type ProgrammingLanguagesConfig []types.CrossPlatformApp

// FontsConfig represents font configuration
type FontsConfig []types.Font

// ShellConfig represents shell configuration
type ShellConfig []types.CrossPlatformApp

// DotfilesConfig represents dotfiles and system configuration
type DotfilesConfig struct {
	Git         []types.GitConfig `mapstructure:"git"`
	SSH         map[string]any    `mapstructure:"ssh"`
	Terminal    map[string]any    `mapstructure:"terminal"`
	GlobalTheme string            `mapstructure:"global_theme"`
}

// DesktopEnvironmentsConfig represents desktop environment configurations
type DesktopEnvironmentsConfig struct {
	GNOME   DesktopEnvConfig `mapstructure:",inline"`
	KDE     DesktopEnvConfig `mapstructure:",inline"`
	MacOS   DesktopEnvConfig `mapstructure:",inline"`
	Windows DesktopEnvConfig `mapstructure:",inline"`
}

// SecurityConfigField represents security configuration within the main config
type SecurityConfigField struct {
	Level                int                                `mapstructure:"level"`
	EnterpriseMode       bool                               `mapstructure:"enterprise_mode"`
	WarnOnOverrides      bool                               `mapstructure:"warn_on_overrides"`
	GlobalOverrides      []SecurityOverrideField            `mapstructure:"global_overrides"`
	AppSpecificOverrides map[string][]SecurityOverrideField `mapstructure:"app_overrides"`
}

// SecurityOverrideField represents a security override within the main config
type SecurityOverrideField struct {
	RuleType string `mapstructure:"rule_type"`
	Pattern  string `mapstructure:"pattern"`
	Reason   string `mapstructure:"reason"`
	AppName  string `mapstructure:"app_name,omitempty"`
	WarnUser bool   `mapstructure:"warn_user"`
}

// GetAllApps returns all applications from the cross-platform configuration
func (s *CrossPlatformSettings) GetAllApps() []types.CrossPlatformApp {
	if s.ApplicationOverrides != nil {
		if s.Catalog != nil && s.Catalog.Source != "" {
			return mergeApplications(s.Catalog.Apps, s.ApplicationOverrides)
		}
		return append([]types.CrossPlatformApp(nil), s.ApplicationOverrides...)
	}
	groups := [][]types.CrossPlatformApp{
		// Terminal applications
		s.Terminal.Development,
		s.Terminal.Utilities,
		s.Terminal.Dependencies,

		// Terminal optional applications
		s.TerminalOptional.Development,
		s.TerminalOptional.Utilities,
		s.TerminalOptional.SystemMonitoring,
		s.TerminalOptional.TerminalEmulators,

		// Desktop applications
		s.Desktop.Productivity,

		// Desktop optional applications
		s.DesktopOptional.Communication,
		s.DesktopOptional.Productivity,
		s.DesktopOptional.System,
		s.DesktopOptional.Browsers,
		s.DesktopOptional.Utilities,

		// Database applications
		s.Databases.Servers,
		s.Databases.Tools,
		s.Databases.Libraries,

		// Programming languages
		s.ProgrammingLanguages,

		// Shell applications
		s.Shell,
	}

	total := 0
	for _, group := range groups {
		total += len(group)
	}

	apps := make([]types.CrossPlatformApp, 0, total)
	for _, group := range groups {
		apps = append(apps, group...)
	}
	if s.Catalog != nil && s.Catalog.Source != "" {
		return mergeApplications(s.Catalog.Apps, apps)
	}
	return apps
}

// GetDefaultApps returns only apps marked as default
func (s *CrossPlatformSettings) GetDefaultApps() []types.CrossPlatformApp {
	var defaultApps []types.CrossPlatformApp
	for _, app := range s.GetAllApps() {
		if app.Default {
			defaultApps = append(defaultApps, app)
		}
	}
	return defaultApps
}

// getDirectoryFilesRecursive returns all YAML files in a directory tree with depth limiting
// Uses filepath.WalkDir (Go 1.16+) for better performance with large directory structures
func getDirectoryFilesRecursive(rootPath string, maxDepth int) ([]string, error) {
	// Validate directory path to prevent traversal attacks
	if !isValidConfigPath(rootPath) {
		return nil, fmt.Errorf("invalid directory path: %s", rootPath)
	}

	if maxDepth < 0 {
		return nil, fmt.Errorf("maxDepth must be non-negative, got %d", maxDepth)
	}

	var yamlFiles []string
	rootPath = filepath.Clean(rootPath)

	// Check if root directory exists first
	if _, err := os.Stat(rootPath); err != nil {
		return nil, fmt.Errorf("failed to access directory %s: %w", rootPath, err)
	}

	err := filepath.WalkDir(rootPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// Log but continue walking for non-critical errors
			log.Debug("Error walking directory", "path", path, "error", err)
			return nil
		}

		// Calculate depth relative to root
		relPath, err := filepath.Rel(rootPath, path)
		if err != nil {
			log.Debug("Failed to calculate relative path", "path", path, "error", err)
			return nil
		}

		// Count directory separators in relative path to determine depth
		depth := 0
		if relPath != "." {
			depth = strings.Count(relPath, string(filepath.Separator))
			// Both files and directories use separator count for depth calculation
			// Files are at the same depth as their parent directory
		}

		// Check depth limit for directories
		if d.IsDir() && depth > maxDepth {
			return filepath.SkipDir
		}

		// Skip directories (we only want files)
		if d.IsDir() {
			return nil
		}

		// Check depth limit for files (file depth = parent directory depth)
		if depth > maxDepth {
			return nil
		}

		filename := d.Name()
		if !isYamlFile(filename) {
			return nil
		}

		if !isValidFilename(filename) {
			log.Warn("Skipping file with invalid name", "file", filename)
			return nil
		}

		// Store slash-normalized relative path for cross-platform consistency
		yamlFiles = append(yamlFiles, filepath.ToSlash(relPath))
		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("failed to walk directory %s: %w", rootPath, err)
	}

	// Sort alphabetically for consistent ordering
	sort.Strings(yamlFiles)

	return yamlFiles, nil
}

// LoadCrossPlatformSettingsContext loads and validates the settings from
// every configuration tier under homeDir.
func LoadCrossPlatformSettingsContext(ctx context.Context, homeDir string) (CrossPlatformSettings, error) {
	return LoadConfigDirs(ctx, homeDir, EffectiveConfigDirs(CrossPlatformSettings{HomeDir: homeDir}), FileApplicationLoader{})
}

// LoadConfigDirs reads and validates an explicit ordered set of configuration tiers.
// This also allows import to validate a candidate tree before changing user files.
func LoadConfigDirs(ctx context.Context, homeDir string, configDirs []string, applicationLoader ApplicationLoader) (CrossPlatformSettings, error) {
	settings, err := loadConfigDirs(homeDir, configDirs, applicationLoader)
	if err != nil {
		return CrossPlatformSettings{}, err
	}
	result, err := ValidateConfigDirs(ctx, settings, configDirs, false)
	if err != nil {
		return CrossPlatformSettings{}, err
	}
	if !result.Valid {
		return CrossPlatformSettings{}, fmt.Errorf("configuration validation failed: %v", result.Diagnostics)
	}
	return settings, nil
}

func loadConfigDirs(homeDir string, configDirs []string, applicationLoader ApplicationLoader) (CrossPlatformSettings, error) {
	log.Info("Loading cross-platform settings", "homeDir", homeDir)

	v := viper.New()
	v.SetConfigType("yaml")

	v.SetDefault("debug_mode", false)
	v.SetDefault("home_dir", homeDir)
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	var settings CrossPlatformSettings
	var catalog []types.CrossPlatformApp
	var desktops DesktopEnvironmentsConfig
	var agentsFromYAML AgentsConfig
	var hasAgentsYAML bool
	var consolidatedApps consolidatedAppSections
	var pluginSection map[string]any
	for _, configDir := range configDirs {
		tier, err := loadLegacyConfigDirectory(configDir)
		if err != nil {
			return CrossPlatformSettings{}, err
		}
		if tierGit, ok, err := loadTierGitConfig(configDir); err != nil {
			return CrossPlatformSettings{}, err
		} else if ok {
			tier.Set("git", tierGit)
		}
		var tierSettings CrossPlatformSettings
		if err := tier.Unmarshal(&tierSettings); err != nil {
			return CrossPlatformSettings{}, fmt.Errorf("decode config directory %s: %w", configDir, err)
		}
		for key, value := range tier.AllSettings() {
			v.Set(key, value)
		}
		// Each block under `plugins:` belongs to one plugin, so a tier that
		// configures one plugin must not drop what a lower tier said about
		// the others.
		tierPlugins, err := loadTierPluginsConfig(configDir)
		if err != nil {
			return CrossPlatformSettings{}, err
		}
		keyFileRoot, err := tierRoot(configDir, configDirs)
		if err != nil {
			return CrossPlatformSettings{}, err
		}
		if apt, ok := tierPlugins["package-manager-apt"].(map[string]any); ok {
			types.SetAptKeyFileRoot(apt, keyFileRoot)
		}
		if len(tierPlugins) > 0 {
			pluginSection, _ = mergePluginSections(pluginSection, tierPlugins).(map[string]any)
		}
		if tierAgents, ok, err := loadTierAgentsConfig(configDir); err != nil {
			return CrossPlatformSettings{}, err
		} else if ok {
			agentsFromYAML = tierAgents
			hasAgentsYAML = true
		}
		// Decode application sections in consolidated YAML files through yaml.v3
		// so InstallOption.Config (mapstructure:"-") is preserved.
		tierSettings.Terminal = TerminalApplicationsConfig{}
		tierSettings.TerminalOptional = TerminalOptionalConfig{}
		tierSettings.Desktop = DesktopApplicationsConfig{}
		tierSettings.DesktopOptional = DesktopOptionalConfig{}
		tierSettings.Databases = DatabasesConfig{}
		tierSettings.ProgrammingLanguages = nil
		tierSettings.Shell = nil
		tierConsolidated, err := loadTierConsolidatedApps(configDir, &tierSettings)
		if err != nil {
			return CrossPlatformSettings{}, err
		}
		legacyApps, err := loadLegacyInitApplications([]string{configDir})
		if err != nil {
			return CrossPlatformSettings{}, err
		}
		directoryApps, err := applicationLoader.LoadApplications([]string{configDir})
		if err != nil {
			return CrossPlatformSettings{}, fmt.Errorf("load application catalog: %w", err)
		}
		if err := loadDirectorySettings(&tierSettings, []string{configDir}); err != nil {
			return CrossPlatformSettings{}, fmt.Errorf("load directory configuration: %w", err)
		}
		for _, app := range slices.Concat(tierSettings.GetAllApps(), legacyApps, directoryApps) {
			app.SetAptKeyFileRoot(keyFileRoot)
		}
		catalog = mergeApplications(catalog, tierSettings.GetAllApps(), legacyApps, directoryApps)

		// Persist canonical settings into the same precedence stream as legacy
		// settings, so a higher tier wins regardless of its file layout.
		consolidatedApps.applyTier(tierSettings, tierConsolidated)
		if tierSettings.Fonts != nil {
			v.Set("fonts", tierSettings.Fonts)
		}
		if tierSettings.Dotfiles.Git != nil {
			v.Set("git", tierSettings.Dotfiles.Git)
		}
		if tierSettings.Dotfiles.SSH != nil {
			v.Set("ssh", tierSettings.Dotfiles.SSH)
		}
		if tierSettings.Dotfiles.Terminal != nil {
			v.Set("terminal", tierSettings.Dotfiles.Terminal)
		}
		if tierSettings.Dotfiles.GlobalTheme != "" {
			v.Set("global_theme", tierSettings.Dotfiles.GlobalTheme)
		}
		mergeDesktopEnvConfig(&desktops.GNOME, tierSettings.DesktopEnvironments.GNOME)
		mergeDesktopEnvConfig(&desktops.KDE, tierSettings.DesktopEnvironments.KDE)
		mergeDesktopEnvConfig(&desktops.MacOS, tierSettings.DesktopEnvironments.MacOS)
		mergeDesktopEnvConfig(&desktops.Windows, tierSettings.DesktopEnvironments.Windows)
	}
	if err := v.Unmarshal(&settings); err != nil {
		return CrossPlatformSettings{}, fmt.Errorf("decode cross-platform settings: %w", err)
	}
	if hasAgentsYAML {
		settings.Agents = agentsFromYAML
	}
	plugins, err := pluginBlocks(pluginSection)
	if err != nil {
		return CrossPlatformSettings{}, fmt.Errorf("decode cross-platform settings: %w", err)
	}
	settings.Plugins = plugins
	consolidatedApps.assignTo(&settings)
	settings.ApplicationOverrides = catalog
	settings.DesktopEnvironments = desktops

	log.Info("Cross-platform settings loaded successfully")
	return settings, nil
}

// tierRoot returns the absolute folder of the shipped, team or user
// configuration that configDir, one of configDirs, belongs to. The folder of a
// profile or a machine belongs to the configuration it is in.
func tierRoot(configDir string, configDirs []string) (string, error) {
	parent := filepath.Dir(configDir)
	if name := filepath.Base(parent); (name == "environments" || name == MachinesDirectory) && slices.Contains(configDirs, filepath.Dir(parent)) {
		configDir = filepath.Dir(parent)
	}
	root, err := filepath.Abs(configDir)
	if err != nil {
		return "", fmt.Errorf("find configuration folder %s: %w", configDir, err)
	}
	return root, nil
}

// Removed ToLegacySettings method - no longer needed without backward compatibility

// GetConfigDir returns the default configuration directory path
func (s *CrossPlatformSettings) GetConfigDir() string {
	if s.HomeDir == "" {
		s.HomeDir = defaultHomeDir()
	}
	return devexpaths.ForHome(s.HomeDir).Defaults()
}

// GetUserConfigDir returns the user override configuration directory path
func (s *CrossPlatformSettings) GetUserConfigDir() string {
	if s.HomeDir == "" {
		s.HomeDir = defaultHomeDir()
	}
	return filepath.Join(devexpaths.ForHome(s.HomeDir).Config, "config")
}

// GetTeamConfigDir returns the team/organization configuration directory path
func (s *CrossPlatformSettings) GetTeamConfigDir() string {
	if s.HomeDir == "" {
		s.HomeDir = defaultHomeDir()
	}
	// Look for team config in environment variable or default location
	if teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR"); teamDir != "" {
		return teamDir
	}
	return filepath.Join(devexpaths.ForHome(s.HomeDir).Config, "team")
}

// GetAllConfigDirs returns the base directory of the default, team and user
// configuration. ConfigTiers lists every tier that loads.
func (s *CrossPlatformSettings) GetAllConfigDirs() (defaultDir, teamDir, userDir string) {
	return s.GetConfigDir(), s.GetTeamConfigDir(), s.GetUserConfigDir()
}

// GetEnvironment returns the current environment (dev, staging, prod, etc.)
func (s *CrossPlatformSettings) GetEnvironment() string {
	// Check environment variable first
	if env := os.Getenv("DEVEX_ENV"); env != "" {
		return env
	}
	if env := os.Getenv("ENVIRONMENT"); env != "" {
		return env
	}
	if env := os.Getenv("NODE_ENV"); env != "" {
		return env
	}
	// A profile chosen with devex profile switch.
	if profile := CurrentProfile(s.HomeDir); profile != "" {
		return profile
	}
	// Default to development
	return "dev"
}

// GetConfigDirsWithEnvironment returns config directories with environment-specific paths
func (s *CrossPlatformSettings) GetConfigDirsWithEnvironment() (defaultDir, teamDir, userDir string, envDirs map[string]string) {
	return s.ConfigDirsForEnvironment(s.GetEnvironment())
}

// ConfigDirsForEnvironment is GetConfigDirsWithEnvironment for a named
// environment (profile) instead of the current one.
func (s *CrossPlatformSettings) ConfigDirsForEnvironment(env string) (defaultDir, teamDir, userDir string, envDirs map[string]string) {
	defaultDir = s.GetConfigDir()
	teamDir = s.GetTeamConfigDir()
	userDir = s.GetUserConfigDir()

	envDirs = map[string]string{
		"default": filepath.Join(defaultDir, "environments", env),
		"team":    filepath.Join(teamDir, "environments", env),
		"user":    filepath.Join(userDir, "environments", env),
	}

	return defaultDir, teamDir, userDir, envDirs
}

// GetApplicationByName returns the application with this name, or else the one
// that installs a package with it, or whose kebab-case name it is.
func (s *CrossPlatformSettings) GetApplicationByName(name string) (*types.AppConfig, error) {
	normalizedName := strings.ToLower(strings.TrimSpace(name))
	allApps := s.GetAllApps()
	for _, app := range allApps {
		legacyApp := app.ToLegacyAppConfig()
		if strings.ToLower(strings.TrimSpace(legacyApp.Name)) == normalizedName {
			return &legacyApp, nil
		}
	}
	for _, app := range allApps {
		opt := app.SelectedOption()
		if strings.ToLower(strings.TrimSpace(opt.InstallCommand())) == normalizedName {
			legacyApp := app.ToLegacyAppConfig()
			return &legacyApp, nil
		}
	}
	slug := types.AppSlug(name)
	for _, app := range allApps {
		if slug != "" && types.AppSlug(app.Name) == slug {
			legacyApp := app.ToLegacyAppConfig()
			return &legacyApp, nil
		}
	}
	return nil, fmt.Errorf("application '%s' not found", name)
}

// CanonicalAppName returns the catalog name of the application that name
// refers to, by name or by its kebab-case form (claude-code for Claude
// Code), or name unchanged when no catalog application matches.
func (s *CrossPlatformSettings) CanonicalAppName(name string) string {
	if app, err := s.GetApplicationByName(name); err == nil && app != nil {
		return app.Name
	}
	return name
}

// GetApplications returns all applications as legacy AppConfig slice
func (s *CrossPlatformSettings) GetApplications() []types.AppConfig {
	allApps := s.GetAllApps()
	apps := make([]types.AppConfig, 0, len(allApps))
	for _, app := range allApps {
		apps = append(apps, app.ToLegacyAppConfig())
	}
	return apps
}

// defaultHomeDir returns the default home directory
func defaultHomeDir() string {
	homeDir, err := devexHomeDir()
	if err != nil {
		return "/tmp" // Fallback
	}
	return homeDir
}

// ToSecurityConfig converts SecurityConfigField to security.SecurityConfig
func (s *SecurityConfigField) ToSecurityConfig() *security.SecurityConfig {
	securityConfig := &security.SecurityConfig{
		Level:                security.SecurityLevel(s.Level),
		EnterpriseMode:       s.EnterpriseMode,
		WarnOnOverrides:      s.WarnOnOverrides,
		GlobalOverrides:      make([]security.SecurityOverride, len(s.GlobalOverrides)),
		AppSpecificOverrides: make(map[string][]security.SecurityOverride),
	}

	// Convert global overrides
	for i, override := range s.GlobalOverrides {
		securityConfig.GlobalOverrides[i] = security.SecurityOverride{
			RuleType: security.SecurityRuleType(override.RuleType),
			Pattern:  override.Pattern,
			Reason:   override.Reason,
			AppName:  override.AppName,
			WarnUser: override.WarnUser,
		}
	}

	// Convert app-specific overrides
	for appName, overrides := range s.AppSpecificOverrides {
		securityOverrides := make([]security.SecurityOverride, len(overrides))
		for i, override := range overrides {
			securityOverrides[i] = security.SecurityOverride{
				RuleType: security.SecurityRuleType(override.RuleType),
				Pattern:  override.Pattern,
				Reason:   override.Reason,
				AppName:  override.AppName,
				WarnUser: override.WarnUser,
			}
		}
		securityConfig.AppSpecificOverrides[appName] = securityOverrides
	}

	return securityConfig
}

// GetSecurityConfig returns the security configuration from CrossPlatformSettings
func (s *CrossPlatformSettings) GetSecurityConfig() *security.SecurityConfig {
	return s.Security.ToSecurityConfig()
}

// LoadSecurityConfigForSettings loads security configuration and applies it to settings
func (s *CrossPlatformSettings) LoadSecurityConfigForSettings() (*security.SecurityConfig, error) {
	if s.ResolvedSecurity != nil {
		return s.ResolvedSecurity, nil
	}
	for _, dir := range EffectiveConfigDirs(*s)[1:] {
		if err := misplacedSecurityFile(s.HomeDir, dir); err != nil && !isShippedSecurityFile(dir) {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "security.yaml"), err)
		}
	}
	// Try to get from embedded config first
	securityConfig := s.GetSecurityConfig()

	// If no embedded config or empty, try loading from separate file
	if securityConfig.Level == 0 && len(securityConfig.GlobalOverrides) == 0 {
		return security.LoadSecurityConfigFromDefaults(s.HomeDir)
	}

	return securityConfig, nil
}

// GetCommandValidator returns a configured command validator
func (s *CrossPlatformSettings) GetCommandValidator() (*security.CommandValidator, error) {
	securityConfig, err := s.LoadSecurityConfigForSettings()
	if err != nil {
		return nil, fmt.Errorf("failed to load security config: %w", err)
	}

	orgPolicy, err := security.LoadOrgPolicy(s.HomeDir)
	if err != nil {
		return nil, err
	}

	return security.NewCommandValidatorWithConfig(securityConfig.Level, securityConfig).WithOrgPolicy(orgPolicy), nil
}

// Security and validation utility functions

// filenameValidationRegex matches valid configuration filenames
// Allows alphanumeric, hyphens, underscores, and dots, but prevents path traversal
var filenameValidationRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*\.(yaml|yml)$`)

// pathTraversalRegex detects potential path traversal attempts
var pathTraversalRegex = regexp.MustCompile(`\.\.[\\/]`)

// isValidFilename validates that a filename is safe to use
// Prevents path traversal and ensures reasonable naming conventions
func isValidFilename(filename string) bool {
	if filename == "" || len(filename) > 255 {
		return false
	}

	// Check for path traversal attempts
	if pathTraversalRegex.MatchString(filename) {
		return false
	}

	// Validate against allowed pattern
	return filenameValidationRegex.MatchString(filename)
}

// isValidConfigPath validates that a file/directory path is within allowed config directories
func isValidConfigPath(path string) bool {
	if path == "" {
		return false
	}

	// Check for path traversal attempts
	if pathTraversalRegex.MatchString(path) {
		return false
	}

	// Ensure path is absolute or within reasonable bounds
	cleanPath := filepath.Clean(path)
	return !strings.Contains(cleanPath, "..")
}

// isYamlFile checks if a filename is a YAML file
func isYamlFile(filename string) bool {
	return strings.HasSuffix(filename, ".yaml") || strings.HasSuffix(filename, ".yml")
}

// File loading utility functions

// loadYamlFileToViper loads a YAML file into a new Viper instance with size limits
// Centralizes file loading logic and provides consistent error handling
func loadYamlFileToViper(filePath string) (*viper.Viper, error) {
	// Check file size before reading for DoS prevention
	fileInfo, err := configoverlay.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat file %s: %w", filePath, err)
	}

	if fileInfo.Size() > maxFileSize {
		return nil, fmt.Errorf("file %s exceeds maximum size limit (%d bytes)", filePath, maxFileSize)
	}

	content, err := configoverlay.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file %s: %w", filePath, err)
	}

	// Validate YAML content isn't empty or malformed
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, fmt.Errorf("config file %s is empty", filePath)
	}

	// Create a new Viper instance for this file
	fileViper := viper.New()
	fileViper.SetConfigType("yaml")

	if err := fileViper.ReadConfig(bytes.NewReader(content)); err != nil {
		return nil, fmt.Errorf("failed to parse YAML file %s: %w", filePath, err)
	}

	return fileViper, nil
}

// Config file caching for performance optimization

// Security and performance constants for cache management
const (
	// Maximum file size to process (10MB)
	maxFileSize = 10 * 1024 * 1024
)
