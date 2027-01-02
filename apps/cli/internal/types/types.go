package types

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
	"gopkg.in/yaml.v3"
)

// BaseConfig defines common fields shared across multiple configurations.
type BaseConfig struct {
	Name        string `mapstructure:"name" yaml:"name"`
	Description string `mapstructure:"description" yaml:"description"`
	Category    string `mapstructure:"category" yaml:"category"`
}

// AppConfig defines the configuration for an application, including its installation method, dependencies, and optional post-install steps.
type AppConfig struct {
	ThirdPartyRepository *ThirdPartyRepository `mapstructure:"third_party_repository" yaml:"third_party_repository,omitempty" json:"third_party_repository,omitempty"`
	StatusCommand        string                `mapstructure:"-" yaml:"-" json:"-"`
	Packages             []string              `mapstructure:"packages" yaml:"packages,omitempty"`
	Options              []string              `mapstructure:"options" yaml:"options,omitempty"`
	BaseConfig           `yaml:",inline" mapstructure:",squash"`
	Default              bool               `mapstructure:"default" yaml:"default"`
	Channel              string             `mapstructure:"channel" yaml:"channel,omitempty"`
	InstallMethod        string             `mapstructure:"install_method" yaml:"install_method"`
	InstallCommand       string             `mapstructure:"install_command" yaml:"install_command"`
	InstallScope         string             `mapstructure:"install_scope" yaml:"install_scope,omitempty"`
	SelfUpdating         bool               `mapstructure:"self_updating" yaml:"self_updating,omitempty"`
	UninstallCommand     string             `mapstructure:"uninstall_command" yaml:"uninstall_command"`
	Dependencies         []string           `mapstructure:"dependencies" yaml:"dependencies"`
	SandboxPrerequisites []string           `mapstructure:"sandbox_prerequisites" yaml:"sandbox_prerequisites,omitempty" json:"sandbox_prerequisites,omitempty"`
	SystemRequirements   SystemRequirements `mapstructure:"system_requirements" yaml:"system_requirements,omitempty"`
	PreInstall           []InstallCommand   `mapstructure:"pre_install" yaml:"pre_install"`
	PostInstall          []InstallCommand   `mapstructure:"post_install" yaml:"post_install"`
	ConfigFiles          []ConfigFile       `mapstructure:"config_files" yaml:"config_files"`
	Themes               []Theme            `mapstructure:"themes" yaml:"themes"`
	ProviderConfig       map[string]any     `mapstructure:"provider_config" yaml:"provider_config,omitempty" json:"provider_config,omitempty"`
	CleanupFiles         []string           `mapstructure:"cleanup_files" yaml:"cleanup_files"`
	Conflicts            []string           `mapstructure:"conflicts" yaml:"conflicts"`
	DockerOptions        DockerOptions      `mapstructure:"docker_options" yaml:"docker_options"`
	Symlink              string             `mapstructure:"symlink" yaml:"symlink"`
	ShellUpdates         []string           `mapstructure:"shell_updates" yaml:"shell_updates"`
}

// DownloadURL returns the url field of the app's provider section.
func (a AppConfig) DownloadURL() string {
	return stringValue(a.ProviderConfig, "url")
}

// IsHookDrivenCurlpipe reports whether this app uses curlpipe purely as a
// hook-driven installation (pre_install/post_install hooks with no url or
// package command).
func (a AppConfig) IsHookDrivenCurlpipe() bool {
	return providers.Policy(a.InstallMethod).ScriptDownload &&
		a.DownloadURL() == "" &&
		a.InstallCommand == "" &&
		len(a.Packages) == 0 &&
		(len(a.PreInstall) > 0 || len(a.PostInstall) > 0)
}

// Validate checks the validity of the AppConfig structure.
func (a *AppConfig) Validate() error {
	if a.InstallMethod != "" && !providers.Policy(a.InstallMethod).Known {
		return providers.MissingPolicyError(a.InstallMethod)
	}
	if len(a.Packages) > 0 || len(a.Options) > 0 {
		if _, err := ResolvePackageInstall(a.InstallMethod, a.InstallCommand, a.Packages, a.Options); err != nil {
			return err
		}
	}
	if err := (Hooks{PreInstall: a.PreInstall, PostInstall: a.PostInstall}).Validate(); err != nil {
		return err
	}
	if a.Name == "" {
		return fmt.Errorf("app name is required")
	}
	if a.InstallMethod == "" {
		return fmt.Errorf("install method is required for app %s", a.Name)
	}
	if providers.Policy(a.InstallMethod).ScriptDownload && a.DownloadURL() == "" && !a.IsHookDrivenCurlpipe() {
		return fmt.Errorf("%s app %s needs a url in its %s section, or install hooks", a.InstallMethod, a.Name, a.InstallMethod)
	}
	if a.InstallMethod == InstallMethodConfig {
		if a.InstallCommand != "" || a.UninstallCommand != "" || len(a.Packages)+len(a.Options)+len(a.ProviderConfig) > 0 {
			return fmt.Errorf("app %s: install method %s takes no command, packages or options", a.Name, InstallMethodConfig)
		}
		return InstallOption{Provider: a.InstallMethod, ConfigFiles: a.ConfigFiles, Hooks: Hooks{PreInstall: a.PreInstall, PostInstall: a.PostInstall}}.CheckConfigMethod()
	}
	// A provider-owned item (mise tools, say) is checked by the plugin's schema.
	if a.InstallCommand == "" && len(a.Packages) == 0 && !a.IsHookDrivenCurlpipe() && !HasStructuredProviderFields(a.ProviderConfig) {
		return fmt.Errorf("install command is required for app %s", a.Name)
	}
	return nil
}

// DockerOptions defines options for Docker containers.
type DockerOptions struct {
	Ports         []string `mapstructure:"ports" yaml:"ports"`
	ContainerName string   `mapstructure:"container_name" yaml:"container_name"`
	Environment   []string `mapstructure:"environment" yaml:"environment"`
	RestartPolicy string   `mapstructure:"restart_policy" yaml:"restart_policy"`
}

// Validate checks the validity of DockerOptions.
func (d *DockerOptions) Validate() error {
	if d.ContainerName == "" {
		return fmt.Errorf("container name is required for DockerOptions")
	}
	return nil
}

// HasProviderSources reports whether the provider section declares a non-empty
// top-level "sources" list without inspecting provider-specific fields.
func (a AppConfig) HasProviderSources() bool {
	return hasProviderSources(a.ProviderConfig)
}

// ConfigFile defines a source and destination for configuration files.
type ConfigFile struct {
	Source      string   `mapstructure:"source" yaml:"source"`
	Destination string   `mapstructure:"destination" yaml:"destination"`
	RequiresAny []string `mapstructure:"requires_any" yaml:"requires_any,omitempty"`
}

// Theme defines a theme configuration.
type Theme struct {
	Name            string       `mapstructure:"name" yaml:"name"`
	ThemeColor      string       `mapstructure:"theme_color" yaml:"theme_color"`
	ThemeBackground string       `mapstructure:"theme_background" yaml:"theme_background"`
	Files           []ConfigFile `mapstructure:"files" yaml:"files"`
}

// Font defines the configuration for a font.
type Font struct {
	Name        string `mapstructure:"name" yaml:"name"`
	Method      string `mapstructure:"method" yaml:"method"`
	URL         string `mapstructure:"url" yaml:"url"`
	ExtractPath string `mapstructure:"extract_path" yaml:"extract_path"`
	Destination string `mapstructure:"destination" yaml:"destination"`
}

// Validate checks the validity of the Font structure.
func (f *Font) Validate() error {
	if f.Name == "" {
		return fmt.Errorf("font name is required")
	}
	if f.Method == "" {
		return fmt.Errorf("install method is required for font %s", f.Name)
	}
	return nil
}

// InstallCommand defines a command to execute during installation.
type InstallCommand struct {
	// ShellInit selects a startup line for bash, zsh, fish or PowerShell.
	ShellInit map[string]string `mapstructure:"shell_init" yaml:"shell_init,omitempty"`
	Path      []string          `mapstructure:"path" yaml:"path,omitempty"`
	// Alias maps the names of shell aliases to what they stand for.
	Alias map[string]string `mapstructure:"alias" yaml:"alias,omitempty" json:"Alias,omitempty"`
	// SystemdUser sets up a unit of the user's own systemd.
	SystemdUser *SystemdUserUnit `mapstructure:"systemd_user" yaml:"systemd_user,omitempty" json:"SystemdUser,omitempty"`
	// Scope defaults to user; system explicitly requests the SDK elevation policy.
	Scope string       `mapstructure:"scope" yaml:"scope,omitempty"`
	Shell string       `mapstructure:"shell" yaml:"shell,omitempty"`
	Copy  *CopyCommand `mapstructure:"copy" yaml:"copy,omitempty"`
	Sleep int          `mapstructure:"sleep" yaml:"sleep,omitempty"`
}

// CopyCommand defines the source and destination for file copying.
type CopyCommand struct {
	Source      string `mapstructure:"source" yaml:"source"`
	Destination string `mapstructure:"destination" yaml:"destination"`
}

// GnomeExtension defines a GNOME extension and its schema files.
type GnomeExtension struct {
	ID string `mapstructure:"id" yaml:"id"`
	// Name is what people call the extension, such as Caffeine.
	Name        string       `mapstructure:"name" yaml:"name,omitempty"`
	SchemaFiles []SchemaFile `mapstructure:"schema_files" yaml:"schema_files"`
}

// SchemaFile defines the source and destination of GNOME schema files.
type SchemaFile struct {
	Source      string `mapstructure:"source" yaml:"source"`
	Destination string `mapstructure:"destination" yaml:"destination"`
}

// GnomeSetting defines GNOME settings and associated key-value pairs.
type GnomeSetting struct {
	Name     string    `mapstructure:"name" yaml:"name"`
	Settings []Setting `mapstructure:"settings" yaml:"settings"`
}

// Setting defines a single GNOME setting key-value pair.
type Setting struct {
	Key   string `mapstructure:"key" yaml:"key"`
	Value any    `mapstructure:"value" yaml:"value"`
}

// DockItem represents an item in the GNOME dock.
type DockItem struct {
	Name        string `mapstructure:"name" yaml:"name"`
	DesktopFile string `mapstructure:"desktop_file" yaml:"desktop_file"`
}

// GitSettings maps Git configuration keys (section[.subsection].key) to their
// single scalar values as YAML text.
type GitSettings map[string]string

// UnmarshalYAML decodes a flat mapping of Git settings, preserving scalar YAML
// text (such as "true" and "536870912"), resolving YAML anchors and merge keys,
// rejecting null, lists, and nested mappings, and validating every key and value
// through gitsettings.Check.
func (g *GitSettings) UnmarshalYAML(node *yaml.Node) error {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node == nil || (node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null") {
		*g = nil
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("settings must be a mapping of Git keys to single values")
	}
	var raw map[string]yaml.Node
	if err := node.Decode(&raw); err != nil {
		return err
	}
	parsed := make(GitSettings, len(raw))
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		val := raw[key]
		for val.Kind == yaml.AliasNode && val.Alias != nil {
			val = *val.Alias
		}
		switch val.Kind {
		case yaml.MappingNode:
			errs = append(errs, fmt.Errorf("settings.%s must be a single value; write nested settings as one key, such as \"pull.rebase: true\"", key))
		case yaml.SequenceNode:
			errs = append(errs, fmt.Errorf("settings.%s must be a single value, not a list", key))
		case yaml.ScalarNode:
			if val.ShortTag() == "!!null" {
				errs = append(errs, fmt.Errorf("settings.%s cannot be null", key))
				continue
			}
			parsed[key] = val.Value
		default:
			errs = append(errs, fmt.Errorf("settings.%s must be a single value", key))
		}
	}
	if err := gitsettings.Check(parsed); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	*g = parsed
	return nil
}

// GitConfig represents Git configuration settings and aliases.
type GitConfig struct {
	Name     string            `mapstructure:"name" yaml:"name,omitempty" json:"name"`
	Email    string            `mapstructure:"email" yaml:"email,omitempty" json:"email"`
	Aliases  map[string]string `mapstructure:"aliases" yaml:"aliases" json:"aliases"`
	Settings GitSettings       `mapstructure:"settings" yaml:"settings,omitempty" json:"settings"`
}

// Repository defines data storage operations
type Repository interface {
	AddApp(appName string) error
	DeleteApp(name string) error
	GetApp(name string) (*AppConfig, error)
	ListApps() ([]AppConfig, error)
	SaveApp(app AppConfig) error
	Set(key string, value string) error
	Get(key string) (string, error)
}

type Database interface {
	Conn() *sql.DB
	Exec(query string, args ...any) error
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Close() error
}

type SystemRepository interface {
	Get(key string) (string, error)
	Set(key, value string) error
	GetAll() (map[string]string, error)
}

// ThemePreferences stores user theme preferences
type ThemePreferences struct {
	GlobalTheme string            `json:"global_theme"`
	AppThemes   map[string]string `json:"app_themes"`
}

// ThemeRepository handles theme preference storage
type ThemeRepository interface {
	GetGlobalTheme() (string, error)
	SetGlobalTheme(theme string) error
	GetAppTheme(appName string) (string, error)
	SetAppTheme(appName, theme string) error
	GetAllThemePreferences() (*ThemePreferences, error)
}

type BaseInstaller interface {
	Install(command string, repo Repository) error
	Uninstall(command string, repo Repository) error
	IsInstalled(command string) (bool, error)
}

// Cross-Platform Configuration Types

// AppSlug is the kebab-case form of an application name, which is also how
// catalog files are named: "Claude Code" becomes "claude-code".
func AppSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	return b.String()
}

// CrossPlatformApp defines an application with shared base fields and an
// ordered list of installation options.
type CrossPlatformApp struct {
	ThirdPartyRepository *ThirdPartyRepository `mapstructure:"third_party_repository" yaml:"third_party_repository,omitempty" json:"third_party_repository,omitempty"`
	Name                 string                `mapstructure:"name" yaml:"name"`
	Description          string                `mapstructure:"description" yaml:"description"`
	Category             string                `mapstructure:"category" yaml:"category"`
	// Role names the kind of app (runtimes, js-packages, desktop-apps, ...),
	// so a user's `stack:` entry for that role picks its install provider.
	Role                 string             `mapstructure:"role" yaml:"role,omitempty"`
	Default              bool               `mapstructure:"default" yaml:"default"`
	DesktopEnvironments  []string           `mapstructure:"desktop_environments" yaml:"desktop_environments,omitempty"`
	DependsOn            []string           `mapstructure:"depends_on" yaml:"depends_on,omitempty"`
	Conflicts            []string           `mapstructure:"conflicts" yaml:"conflicts,omitempty"`
	ConfigFiles          []ConfigFile       `mapstructure:"config_files" yaml:"config_files,omitempty"`
	Themes               []Theme            `mapstructure:"themes" yaml:"themes,omitempty"`
	Hooks                Hooks              `mapstructure:"hooks" yaml:"hooks,omitempty"`
	Verify               Verify             `mapstructure:"verify" yaml:"verify,omitempty"`
	SetupHint            string             `mapstructure:"setup_hint" yaml:"setup_hint,omitempty"`
	SystemRequirements   SystemRequirements `mapstructure:"system_requirements" yaml:"system_requirements,omitempty"`
	SandboxPrerequisites []string           `mapstructure:"sandbox_prerequisites" yaml:"sandbox_prerequisites,omitempty"`
	Install              []InstallOption    `mapstructure:"install" yaml:"install,omitempty"`

	// SelectedOptionID records an explicit option id chosen via WithChannel so
	// persisted installed definitions preserve the installed channel while
	// keeping Install in catalog order.
	SelectedOptionID string `mapstructure:"-" yaml:"-" json:"selected_option_id,omitempty"`

	// Backend is how Docker Desktop on Windows runs Linux containers. It is empty
	// while nothing decided it, and for every other application.
	Backend string `mapstructure:"-" yaml:"-" json:"backend,omitempty"`

	// DependencyApps names the catalog applications install selection or setup
	// planning resolved this app's dependencies to, whether or not they are
	// part of the run. It is nil until resolved; see InRunDependencies.
	DependencyApps []string `mapstructure:"-" yaml:"-" json:"-"`
}

var catalogPlatform = sync.OnceValue(platform.DetectPlatform)

// catalogOS names the operating system whose catalog entries apply.
var catalogOS = runtime.GOOS

// CatalogOS returns the operating system used for catalog selection.
func CatalogOS() string {
	return catalogOS
}

// PinCatalogOSForTesting makes catalog selection use goos instead of the host
// operating system, so specs that model one platform's entries behave the same
// on every host. It returns a function that restores the previous value.
// Production code must not call it.
func PinCatalogOSForTesting(goos string) (restore func()) {
	previous := catalogOS
	catalogOS = goos
	return func() { catalogOS = previous }
}

// catalogArch names the Go architecture used for catalog selection.
var catalogArch = runtime.GOARCH

// CatalogArch returns the Go architecture used for catalog selection.
func CatalogArch() string {
	return catalogArch
}

// PinCatalogArchForTesting pins the architecture used for catalog selection.
// It returns a function that restores the previous value. Production code must
// not call it.
func PinCatalogArchForTesting(goarch string) (restore func()) {
	previous := catalogArch
	catalogArch = goarch
	return func() { catalogArch = previous }
}

func catalogArchitecture(arch string) string {
	switch arch {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	default:
		return arch
	}
}

// DesktopEnvironmentGraphical matches any graphical desktop environment and
// marks applications that must be skipped on headless Linux hosts.
const DesktopEnvironmentGraphical = "graphical"

// ResolvedOption folds app-level base fields into opt according to override
// precedence:
//   - depends_on is the tools opt's provider requires (ProviderRequirements),
//     then app.DependsOn and opt.DependsOn (preserving order)
//   - verify.binary and verify.status_commands inherit independently
//   - hooks, system_requirements, config_files, themes, and
//     sandbox_prerequisites use the option-level value when set, replacing the
//     app-level value without merging.
func (app CrossPlatformApp) ResolvedOption(opt InstallOption) InstallOption {
	opt.DependsOn = unionStrings(app.DependsOn, opt.DependsOn)
	opt.DependsOn = withProviderRequirements(app.Name, opt)
	if opt.Hooks.IsEmpty() {
		opt.Hooks = app.Hooks
	}
	if opt.Verify.Binary == "" {
		opt.Verify.Binary = app.Verify.Binary
	}
	if len(opt.Verify.StatusCommands) == 0 {
		opt.Verify.StatusCommands = app.Verify.StatusCommands
	}
	opt.Verify.RecheckConfig = opt.Verify.RecheckConfig || app.Verify.RecheckConfig
	if reflect.DeepEqual(opt.SystemRequirements, SystemRequirements{}) {
		opt.SystemRequirements = app.SystemRequirements
	}
	if opt.SystemRequirements.DockerDesktop {
		opt.SystemRequirements.DesktopProvider = opt.Provider
		if catalogOS == "windows" {
			opt = withDockerBackend(opt, app.Backend)
		}
	}
	if len(opt.ConfigFiles) == 0 {
		opt.ConfigFiles = app.ConfigFiles
	}
	if len(opt.Themes) == 0 {
		opt.Themes = app.Themes
	}
	if len(opt.SandboxPrerequisites) == 0 {
		opt.SandboxPrerequisites = app.SandboxPrerequisites
	}
	return opt
}

func unionStrings(base, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{base, extra} {
		for _, item := range list {
			key := strings.ToLower(strings.TrimSpace(item))
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// selectRawOption picks the matching option for (goos, detected). When
// explicitID is non-empty, only options with that id are considered.
// Among matching options, prefers exact distro ID > ID_LIKE parent (nearest
// first) > OS-only or empty platforms; ties go by list order.
func (app CrossPlatformApp) selectRawOption(goos string, detected platform.DetectionResult, explicitID string) (InstallOption, bool) {
	bestRank := rankNoMatch
	bestIdx := -1
	for i, opt := range app.Install {
		if explicitID != "" && !strings.EqualFold(opt.OptionID(), explicitID) {
			continue
		}
		rank, ok := opt.PlatformRank(goos, detected)
		if !ok {
			continue
		}
		if rank < bestRank {
			bestRank = rank
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return InstallOption{}, false
	}
	return app.Install[bestIdx], true
}

// SelectedOption returns the resolved install option for the current host
// platform (honoring any channel chosen via WithChannel) with app-level fields
// folded in. Returns a zero InstallOption when unsupported on this host.
func (app CrossPlatformApp) SelectedOption() InstallOption {
	opt, ok := app.SelectedOptionForPlatform(catalogOS, currentCatalogPlatform())
	if !ok {
		return InstallOption{}
	}
	return opt
}

// SelectedOptionForPlatform returns the resolved install option matching
// (goos, detected) with app-level fields folded in. ok is false when no option
// matches.
func (app CrossPlatformApp) SelectedOptionForPlatform(goos string, detected platform.DetectionResult) (InstallOption, bool) {
	raw, ok := app.selectRawOption(goos, detected, app.SelectedOptionID)
	if !ok {
		return InstallOption{}, false
	}
	return app.ResolvedOption(raw), true
}

// SelectableOptionsForHost returns the resolved install options selectable on
// (goos, detected): for each distinct option id (case-insensitive), the option
// selectRawOption picks for that id, in catalog order.
func (app CrossPlatformApp) SelectableOptionsForHost(goos string, detected platform.DetectionResult) []InstallOption {
	var out []InstallOption
	seen := make(map[string]bool, len(app.Install))
	for _, opt := range app.Install {
		id := opt.OptionID()
		key := strings.ToLower(id)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if chosen, ok := app.selectRawOption(goos, detected, id); ok {
			out = append(out, app.ResolvedOption(chosen))
		}
	}
	return out
}

// IsSupported reports whether the application has an install option matching
// the current platform.
func (app CrossPlatformApp) IsSupported() bool {
	opt, ok := app.selectRawOption(catalogOS, currentCatalogPlatform(), app.SelectedOptionID)
	return ok && strings.TrimSpace(opt.Provider) != ""
}

// RequiresGraphicalDesktop reports whether the application declares a graphical
// desktop requirement and should be skipped on headless Linux hosts.
func (app *CrossPlatformApp) RequiresGraphicalDesktop() bool {
	for _, env := range app.DesktopEnvironments {
		if env == DesktopEnvironmentGraphical {
			return true
		}
	}
	return false
}

// IsCompatibleWithDesktopEnvironment checks if the app is compatible with the specified desktop environment
func (app *CrossPlatformApp) IsCompatibleWithDesktopEnvironment(desktopEnv string) bool {
	// If no desktop environments specified, assume compatible with all
	if len(app.DesktopEnvironments) == 0 {
		return true
	}

	// Check if the desktop environment is in the compatibility list
	for _, env := range app.DesktopEnvironments {
		if env == desktopEnv {
			return true
		}
		// Handle special cases for desktop environment families
		if env == "gnome-family" && (desktopEnv == "gnome" || desktopEnv == "unity" || desktopEnv == "cinnamon") {
			return true
		}
		if env == "all" {
			return true
		}
		if env == DesktopEnvironmentGraphical && desktopEnv != "" && desktopEnv != "none" && desktopEnv != "headless" && desktopEnv != "unknown" {
			return true
		}
	}

	return false
}

// Validate checks if the CrossPlatformApp configuration is valid
func (app *CrossPlatformApp) Validate() error {
	if err := app.ValidateDefinition(); err != nil {
		return err
	}
	if !app.IsSupported() {
		return fmt.Errorf("app %s is not supported on %s", app.Name, catalogOS)
	}

	opt := app.SelectedOption()
	if opt.Provider == "" {
		return fmt.Errorf("provider is required for app %s on %s", app.Name, catalogOS)
	}

	return nil
}

// ValidateDefinition checks the application independently of the running host.
func (app *CrossPlatformApp) ValidateDefinition() error {
	if err := app.Verify.ValidateStatusCommands(app.Install); err != nil {
		return err
	}
	if err := app.Hooks.Validate(); err != nil {
		return err
	}
	for i, opt := range app.Install {
		if err := opt.Verify.ValidateStatusCommands(app.Install[i : i+1]); err != nil {
			return fmt.Errorf("install[%d]: %w", i, err)
		}
		if err := opt.ValidateShellActions(); err != nil {
			return err
		}
		if err := app.ResolvedOption(opt).CheckConfigMethod(); err != nil {
			return fmt.Errorf("install[%d]: %w", i, err)
		}
		if strings.EqualFold(strings.TrimSpace(opt.ID), ChannelOfficial) {
			return fmt.Errorf("install[%d]: id %q is reserved", i, ChannelOfficial)
		}
		for _, p := range opt.Platforms {
			if _, err := ParsePlatformSpec(p); err != nil {
				return fmt.Errorf("install[%d]: %w", i, err)
			}
		}
		id := strings.ToLower(opt.OptionID())
		if id != "" {
			for j := 0; j < i; j++ {
				if strings.ToLower(app.Install[j].OptionID()) != id {
					continue
				}
				if !OptionsDisjointOnPlatforms(app.Install[j], opt) {
					return fmt.Errorf("install[%d]: duplicate install option id %q", i, opt.OptionID())
				}
			}
		}
	}
	if app.Name == "" {
		return fmt.Errorf("app name is required")
	}

	return nil
}

// Clone returns a deep copy of CrossPlatformApp so mutating slices or provider
// configuration maps on the original cannot affect snapshots.
func (app CrossPlatformApp) Clone() CrossPlatformApp {
	cloned := app
	cloned.Verify.StatusCommands = maps.Clone(app.Verify.StatusCommands)
	cloned.DesktopEnvironments = append([]string(nil), app.DesktopEnvironments...)
	cloned.DependsOn = append([]string(nil), app.DependsOn...)
	cloned.Conflicts = append([]string(nil), app.Conflicts...)
	cloned.Hooks = Hooks{
		PreInstall:  append([]InstallCommand(nil), app.Hooks.PreInstall...),
		PostInstall: append([]InstallCommand(nil), app.Hooks.PostInstall...),
	}
	cloned.SystemRequirements = app.SystemRequirements.Clone()
	cloned.ConfigFiles = append([]ConfigFile(nil), app.ConfigFiles...)
	cloned.Themes = append([]Theme(nil), app.Themes...)
	cloned.SandboxPrerequisites = append([]string(nil), app.SandboxPrerequisites...)
	cloned.DependencyApps = slices.Clone(app.DependencyApps)
	if app.Install != nil {
		cloned.Install = make([]InstallOption, len(app.Install))
		for i, opt := range app.Install {
			cloned.Install[i] = opt.Clone()
		}
	}
	return cloned
}

// ToLegacyAppConfig converts a CrossPlatformApp to the flat AppConfig format
// used by repositories, templates, and package query helpers.
func (app *CrossPlatformApp) ToLegacyAppConfig() AppConfig {
	opt := app.SelectedOption()

	var installCommand string
	var packages, options []string
	// `docker run a b` would run b inside a, so several images stay packages.
	if opt.Provider == InstallMethodPlugin || (providers.Policy(opt.Provider).Verb != "" && !opt.ListsSeveralItems()) || len(opt.Packages()) == 0 {
		installCommand = opt.InstallCommand()
	} else {
		packages = opt.Packages()
		options = opt.PackageFlags()
	}

	return AppConfig{
		BaseConfig: BaseConfig{
			Name:        app.Name,
			Description: app.Description,
			Category:    app.Category,
		},
		ThirdPartyRepository: app.ThirdPartyRepository,
		StatusCommand:        opt.StatusCommand(),
		Default:              app.Default,
		Channel:              opt.OptionID(),
		InstallMethod:        opt.Provider,
		InstallCommand:       installCommand,
		InstallScope:         opt.Scope,
		SelfUpdating:         opt.SelfUpdating,
		Packages:             packages,
		Options:              options,
		UninstallCommand:     opt.UninstallCommand(),
		Dependencies:         opt.DependsOn,
		SandboxPrerequisites: opt.SandboxPrerequisites,
		PreInstall:           opt.Hooks.PreInstall,
		PostInstall:          opt.Hooks.PostInstall,
		ConfigFiles:          opt.ConfigFiles,
		Themes:               opt.Themes,
		ProviderConfig:       cloneAnyMap(opt.Config),
		CleanupFiles:         opt.CleanupFiles(),
		Conflicts:            app.Conflicts,
		SystemRequirements:   opt.SystemRequirements,
	}
}

// ValidPackageNamePattern matches safe package names without leading dashes or
// shell metacharacters.
var ValidPackageNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]*$`)

// SystemRequirements defines system-level requirements for an application
type SystemRequirements struct {
	DockerDesktop bool `mapstructure:"docker_desktop" yaml:"docker_desktop,omitempty"`
	// DesktopProvider is the provider that installs Docker Desktop, filled by
	// ResolvedOption: it decides who asks for administrator rights.
	DesktopProvider string `mapstructure:"-" yaml:"-" json:"-"`
	// DesktopBackend is how Docker Desktop on Windows will run containers.
	DesktopBackend       string   `mapstructure:"-" yaml:"-" json:"-"`
	MinMemoryMB          int      `mapstructure:"min_memory_mb" yaml:"min_memory_mb,omitempty"`
	MinDiskSpaceMB       int      `mapstructure:"min_disk_space_mb" yaml:"min_disk_space_mb,omitempty"`
	DockerVersion        string   `mapstructure:"docker_version" yaml:"docker_version,omitempty"`
	DockerComposeVersion string   `mapstructure:"docker_compose_version" yaml:"docker_compose_version,omitempty"`
	GoVersion            string   `mapstructure:"go_version" yaml:"go_version,omitempty"`
	NodeVersion          string   `mapstructure:"node_version" yaml:"node_version,omitempty"`
	PythonVersion        string   `mapstructure:"python_version" yaml:"python_version,omitempty"`
	RubyVersion          string   `mapstructure:"ruby_version" yaml:"ruby_version,omitempty"`
	JavaVersion          string   `mapstructure:"java_version" yaml:"java_version,omitempty"`
	GitVersion           string   `mapstructure:"git_version" yaml:"git_version,omitempty"`
	KubectlVersion       string   `mapstructure:"kubectl_version" yaml:"kubectl_version,omitempty"`
	RequiredCommands     []string `mapstructure:"required_commands" yaml:"required_commands,omitempty"`
	RequiredServices     []string `mapstructure:"required_services" yaml:"required_services,omitempty"`
	RequiredPorts        []int    `mapstructure:"required_ports" yaml:"required_ports,omitempty"`
	RequiredEnvVars      []string `mapstructure:"required_env_vars" yaml:"required_env_vars,omitempty"`
	ConflictingPackages  []string `mapstructure:"conflicting_packages" yaml:"conflicting_packages,omitempty"`
}

// Clone returns a deep copy of sr so mutating slices on one copy cannot affect
// snapshots or sibling options.
func (sr SystemRequirements) Clone() SystemRequirements {
	cloned := sr
	cloned.RequiredCommands = slices.Clone(sr.RequiredCommands)
	cloned.RequiredServices = slices.Clone(sr.RequiredServices)
	cloned.RequiredPorts = slices.Clone(sr.RequiredPorts)
	cloned.RequiredEnvVars = slices.Clone(sr.RequiredEnvVars)
	cloned.ConflictingPackages = slices.Clone(sr.ConflictingPackages)
	return cloned
}

// Validate checks if the system requirements are valid
func (sr *SystemRequirements) Validate() error {
	// Basic validation for memory and disk space
	if sr.MinMemoryMB < 0 {
		return fmt.Errorf("minimum memory cannot be negative")
	}
	if sr.MinDiskSpaceMB < 0 {
		return fmt.Errorf("minimum disk space cannot be negative")
	}

	// Validate version strings have proper format (basic check)
	versions := map[string]string{
		"docker":         sr.DockerVersion,
		"docker-compose": sr.DockerComposeVersion,
		"go":             sr.GoVersion,
		"node":           sr.NodeVersion,
		"python":         sr.PythonVersion,
		"ruby":           sr.RubyVersion,
		"java":           sr.JavaVersion,
		"git":            sr.GitVersion,
		"kubectl":        sr.KubectlVersion,
	}

	for tool, version := range versions {
		if version != "" && !isValidVersionString(version) {
			return fmt.Errorf("invalid version format for %s: %s", tool, version)
		}
	}

	for _, pkg := range sr.ConflictingPackages {
		if !ValidPackageNamePattern.MatchString(pkg) {
			return fmt.Errorf("invalid conflicting package name %q", pkg)
		}
	}

	return nil
}

// isValidVersionString checks if a version string follows common patterns
func isValidVersionString(version string) bool {
	if version == "" {
		return true
	}
	// Accept patterns like: "1.13+", ">=1.19", "^18.0.0", "~2.7.0", "1.2.3", "latest"
	// This is a basic check - could be enhanced with regex for more strict validation
	return len(version) > 0 && (version == "latest" ||
		(len(version) >= 3 && (version[0] >= '0' && version[0] <= '9') ||
			version[0] == '>' || version[0] == '<' || version[0] == '^' || version[0] == '~'))
}

// ThirdPartyRepository describes the repository an application enables.
type ThirdPartyRepository struct {
	ID          string `mapstructure:"id" yaml:"id" json:"id"`
	Explanation string `mapstructure:"explanation" yaml:"explanation" json:"explanation"`
}
