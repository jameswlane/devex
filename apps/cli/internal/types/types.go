package types

import (
	"context"
	"database/sql"
	"fmt"
	"os/user"
	"runtime"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// BaseConfig defines common fields shared across multiple configurations.
type BaseConfig struct {
	Name        string `mapstructure:"name" yaml:"name"`
	Description string `mapstructure:"description" yaml:"description"`
	Category    string `mapstructure:"category" yaml:"category"`
}

// AppConfig defines the configuration for an application, including its installation method, dependencies, and optional post-install steps.
type AppConfig struct {
	Verification       sdk.ArtifactVerification `mapstructure:"verification" yaml:"verification,omitempty"`
	Packages           []string                 `mapstructure:"packages" yaml:"packages,omitempty"`
	Options            []string                 `mapstructure:"options" yaml:"options,omitempty"`
	BaseConfig         `yaml:",inline" mapstructure:",squash"`
	Default            bool               `mapstructure:"default" yaml:"default"`
	Channel            string             `mapstructure:"channel" yaml:"channel,omitempty"`
	InstallMethod      string             `mapstructure:"install_method" yaml:"install_method"`
	InstallCommand     string             `mapstructure:"install_command" yaml:"install_command"`
	InstallScope       string             `mapstructure:"install_scope" yaml:"install_scope,omitempty"`
	SelfUpdating       bool               `mapstructure:"self_updating" yaml:"self_updating,omitempty"`
	UninstallCommand   string             `mapstructure:"uninstall_command" yaml:"uninstall_command"`
	Dependencies       []string           `mapstructure:"dependencies" yaml:"dependencies"`
	SystemRequirements SystemRequirements `mapstructure:"system_requirements" yaml:"system_requirements,omitempty"`
	PreInstall         []InstallCommand   `mapstructure:"pre_install" yaml:"pre_install"`
	PostInstall        []InstallCommand   `mapstructure:"post_install" yaml:"post_install"`
	ConfigFiles        []ConfigFile       `mapstructure:"config_files" yaml:"config_files"`
	Themes             []Theme            `mapstructure:"themes" yaml:"themes"`
	AptSources         []AptSource        `mapstructure:"apt_sources" yaml:"apt_sources"`
	CleanupFiles       []string           `mapstructure:"cleanup_files" yaml:"cleanup_files"`
	Conflicts          []string           `mapstructure:"conflicts" yaml:"conflicts"`
	DockerOptions      DockerOptions      `mapstructure:"docker_options" yaml:"docker_options"`
	DownloadURL        string             `mapstructure:"download_url" yaml:"download_url"`
	InstallDir         string             `mapstructure:"install_dir" yaml:"install_dir"`
	InstalledBinary    string             `mapstructure:"installed_binary" yaml:"installed_binary,omitempty"`
	Symlink            string             `mapstructure:"symlink" yaml:"symlink"`
	ShellUpdates       []string           `mapstructure:"shell_updates" yaml:"shell_updates"`
}

// IsHookDrivenCurlpipe reports whether this app uses curlpipe purely as a
// hook-driven installation (pre_install/post_install hooks with no download_url
// or package command).
func (a AppConfig) IsHookDrivenCurlpipe() bool {
	return a.InstallMethod == "curlpipe" &&
		a.DownloadURL == "" &&
		a.InstallCommand == "" &&
		len(a.Packages) == 0 &&
		(len(a.PreInstall) > 0 || len(a.PostInstall) > 0)
}

// Validate checks the validity of the AppConfig structure.
func (a *AppConfig) Validate() error {
	if err := (OSConfig{InstallMethod: a.InstallMethod, InstallCommand: a.InstallCommand, Packages: a.Packages, Options: a.Options, PreInstall: a.PreInstall, PostInstall: a.PostInstall}).ValidateShellActions(); err != nil {
		return err
	}
	if a.Name == "" {
		return fmt.Errorf("app name is required")
	}
	if a.InstallMethod == "" {
		return fmt.Errorf("install method is required for app %s", a.Name)
	}
	if a.InstallMethod == "apt" {
		for i, source := range a.AptSources {
			if source.SourceRepo == "" || source.SourceName == "" {
				return fmt.Errorf("APT source at index %d must have repo and list_file defined", i)
			}
			if source.KeySource == "" || source.KeyName == "" {
				return fmt.Errorf("APT source at index %d must include a GPG key URL", i)
			}
		}
	}
	if a.InstallMethod == "curlpipe" && a.DownloadURL == "" && !a.IsHookDrivenCurlpipe() {
		return fmt.Errorf("download URL is required for app %s with install method curlpipe", a.Name)
	}
	if a.InstallCommand == "" && len(a.Packages) == 0 && a.InstallMethod != "curlpipe" {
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

// AptSource defines a source repository for APT.
type AptSource struct {
	KeySource      string `mapstructure:"key_source" yaml:"key_source"`
	KeyName        string `mapstructure:"key_name" yaml:"key_name"`
	KeyFingerprint string `mapstructure:"key_fingerprint" yaml:"key_fingerprint"` // SECURITY: GPG key fingerprint for validation
	SourceRepo     string `mapstructure:"source_repo" yaml:"source_repo"`
	SourceName     string `mapstructure:"source_name" yaml:"source_name"`
	RequireDearmor bool   `mapstructure:"require_dearmor" yaml:"require_dearmor"`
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
	ShellInit map[string]string `mapstructure:"shell_init" yaml:"shell_init,omitempty"`
	Path      []string          `mapstructure:"path" yaml:"path,omitempty"`
	// Scope defaults to user; system explicitly requests the SDK elevation policy.
	Scope             string       `mapstructure:"scope" yaml:"scope,omitempty"`
	Shell             string       `mapstructure:"shell" yaml:"shell,omitempty"`
	UpdateShellConfig string       `mapstructure:"update_shell_config" yaml:"update_shell_config,omitempty"`
	Copy              *CopyCommand `mapstructure:"copy" yaml:"copy,omitempty"`
	Command           string       `mapstructure:"command" yaml:"command,omitempty"`
	Sleep             int          `mapstructure:"sleep" yaml:"sleep,omitempty"`
}

// CopyCommand defines the source and destination for file copying.
type CopyCommand struct {
	Source      string `mapstructure:"source" yaml:"source"`
	Destination string `mapstructure:"destination" yaml:"destination"`
}

// GnomeExtension defines a GNOME extension and its schema files.
type GnomeExtension struct {
	ID          string       `mapstructure:"id" yaml:"id"`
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

// GitConfig represents Git configuration settings and aliases.
type GitConfig struct {
	Aliases  map[string]string `mapstructure:"aliases" yaml:"aliases"`
	Settings struct {
		Pull Pull `mapstructure:"pull" yaml:"pull"`
	} `mapstructure:"settings" yaml:"settings"`
}

// Pull defines Git pull settings.
type Pull struct {
	Rebase      bool `mapstructure:"rebase" yaml:"rebase"`
	FastForward bool `mapstructure:"fast_forward" yaml:"fast_forward"`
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

// Installer defines installation methods
type Installer interface {
	Install(app *AppConfig) error
	Uninstall(app *AppConfig) error
	IsInstalled(app *AppConfig) (bool, error)
}

// CommandRunner defines shell command execution
type CommandRunner interface {
	Run(command string) error
	RunWithOutput(command string) (string, error)
}

// ConfigLoader defines configuration loading
type ConfigLoader interface {
	Load() error
	Get(key string) any
	Set(key string, value any)
}

type Database interface {
	Conn() *sql.DB
	Exec(query string, args ...any) error
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Close() error
}

type SchemaRepository interface {
	GetVersion() (int, error)
	SetVersion(version int) error
	ApplyMigrations(query string) error
	RollbackMigrations(migrationsDir string, targetVersion int) error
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

type CommandExecutor interface {
	RunCommand(ctx context.Context, name string, args ...string) (string, error)
}

type UserProvider interface {
	Current() (*user.User, error)
	Lookup(username string) (*user.User, error)
}

type FileSystem interface {
	Copy(src, dst string) error
	Exists(path string) bool
	MkdirAll(path string) error
	ReadFile(filename string) ([]byte, error)
	WriteFile(filename string, data []byte) error
}

type Logger interface {
	Debug(msg string, args ...any)
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

type Cache interface {
	Get(key string) (any, bool)
	Set(key string, value any) error
	Delete(key string) error
}

type Validator interface {
	Validate() error
}

// PackageManager defines package management operations
type PackageManager interface {
	Install(packages ...string) error
	Uninstall(packages ...string) error
	Update() error
	IsInstalled(pkg string) (bool, error)
}

// SystemService defines service management operations
type SystemService interface {
	Start(service string) error
	Stop(service string) error
	Restart(service string) error
	Enable(service string) error
	Disable(service string) error
	Status(service string) (bool, error)
}

// ShellConfig defines shell configuration operations
type ShellConfig interface {
	AddToPath(path string) error
	AddAlias(name, command string) error
	AddEnvironmentVariable(name, value string) error
	LoadConfig() error
	SaveConfig() error
}

// Cross-Platform Configuration Types

// OSConfig defines OS-specific installation configuration
// PlatformRequirement defines OS and version requirements for an installation method
type PlatformRequirement struct {
	OS                   string   `mapstructure:"os" yaml:"os"`
	Version              string   `mapstructure:"version" yaml:"version,omitempty"`
	Arch                 string   `mapstructure:"arch" yaml:"arch,omitempty"`
	PlatformDependencies []string `mapstructure:"dependencies" yaml:"dependencies,omitempty"`
}

type OSConfig struct {
	Verification         sdk.ArtifactVerification `mapstructure:"verification" yaml:"verification,omitempty"`
	Packages             []string                 `mapstructure:"packages" yaml:"packages,omitempty"`
	Options              []string                 `mapstructure:"options" yaml:"options,omitempty"`
	Channel              string                   `mapstructure:"channel" yaml:"channel,omitempty"`
	InstallMethod        string                   `mapstructure:"install_method" yaml:"install_method"`
	InstallCommand       string                   `mapstructure:"install_command" yaml:"install_command"`
	InstallScope         string                   `mapstructure:"install_scope" yaml:"install_scope,omitempty"`
	SelfUpdating         bool                     `mapstructure:"self_updating" yaml:"self_updating,omitempty"`
	UninstallCommand     string                   `mapstructure:"uninstall_command" yaml:"uninstall_command"`
	OfficialSupport      bool                     `mapstructure:"official_support" yaml:"official_support,omitempty"`
	PlatformRequirements []PlatformRequirement    `mapstructure:"platform_requirements" yaml:"platform_requirements,omitempty"`
	AptSources           []AptSource              `mapstructure:"apt_sources" yaml:"apt_sources,omitempty"`
	BrewCask             bool                     `mapstructure:"brew_cask" yaml:"brew_cask,omitempty"`
	BrewTap              string                   `mapstructure:"brew_tap" yaml:"brew_tap,omitempty"`
	DownloadURL          string                   `mapstructure:"download_url" yaml:"download_url,omitempty"`
	// InstalledBinary names the executable a script or download installs
	// (curlpipe, appimage). Setup skips the app when it is already present.
	InstalledBinary      string             `mapstructure:"installed_binary" yaml:"installed_binary,omitempty"`
	ExtractPath          string             `mapstructure:"extract_path" yaml:"extract_path,omitempty"`
	Destination          string             `mapstructure:"destination" yaml:"destination,omitempty"`
	Dependencies         []string           `mapstructure:"dependencies" yaml:"dependencies,omitempty"`
	SandboxPrerequisites []string           `mapstructure:"sandbox_prerequisites" yaml:"sandbox_prerequisites,omitempty"`
	SystemRequirements   SystemRequirements `mapstructure:"system_requirements" yaml:"system_requirements,omitempty"`
	PreInstall           []InstallCommand   `mapstructure:"pre_install" yaml:"pre_install,omitempty"`
	PostInstall          []InstallCommand   `mapstructure:"post_install" yaml:"post_install,omitempty"`
	Alternatives         []OSConfig         `mapstructure:"alternatives" yaml:"alternatives,omitempty"`
	ConfigFiles          []ConfigFile       `mapstructure:"config_files" yaml:"config_files,omitempty"`
	Themes               []Theme            `mapstructure:"themes" yaml:"themes,omitempty"`
	CleanupFiles         []string           `mapstructure:"cleanup_files" yaml:"cleanup_files,omitempty"`
	Conflicts            []string           `mapstructure:"conflicts" yaml:"conflicts,omitempty"`
}

// IsHookDrivenCurlpipe reports whether this OS config uses curlpipe purely as
// a hook-driven installation (pre_install/post_install hooks with no
// download_url or package command).
func (config OSConfig) IsHookDrivenCurlpipe() bool {
	return config.InstallMethod == "curlpipe" &&
		config.DownloadURL == "" &&
		config.InstallCommand == "" &&
		len(config.Packages) == 0 &&
		(len(config.PreInstall) > 0 || len(config.PostInstall) > 0)
}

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

// CrossPlatformApp defines an application with OS-specific installation methods
type CrossPlatformApp struct {
	Name                string   `mapstructure:"name" yaml:"name"`
	Description         string   `mapstructure:"description" yaml:"description"`
	Category            string   `mapstructure:"category" yaml:"category"`
	Default             bool     `mapstructure:"default" yaml:"default"`
	DesktopEnvironments []string `mapstructure:"desktop_environments" yaml:"desktop_environments,omitempty"`
	Linux               OSConfig `mapstructure:"linux" yaml:"linux,omitempty"`
	MacOS               OSConfig `mapstructure:"macos" yaml:"macos,omitempty"`
	Windows             OSConfig `mapstructure:"windows" yaml:"windows,omitempty"`
	AllPlatforms        OSConfig `mapstructure:"all_platforms" yaml:"all_platforms,omitempty"`
	// SetupHint is a next step `devex setup` shows when it installs the app,
	// such as how to check that the tool works.
	SetupHint       string `mapstructure:"setup_hint" yaml:"setup_hint,omitempty"`
	defaultChannel  string
	selectedChannel string
	catalogOrder    []string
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

// GetOSConfig returns the appropriate OS configuration for the current platform
func (app *CrossPlatformApp) GetOSConfig() OSConfig {
	return app.selectOSConfig().withBrewSelection().withArchitecture(catalogArch)
}

// ArchitecturePlaceholder in an APT source line stands for the host's dpkg
// architecture, as `dpkg --print-architecture` reports it.
const ArchitecturePlaceholder = "%ARCHITECTURE%"

// catalogArch names the Go architecture whose dpkg name replaces the placeholder.
var catalogArch = runtime.GOARCH

// CatalogArch returns the Go architecture used for catalog selection.
func CatalogArch() string {
	return catalogArch
}

// PinCatalogArchForTesting makes placeholder replacement use goarch instead of
// the host architecture. It returns a function that restores the previous
// value. Production code must not call it.
func PinCatalogArchForTesting(goarch string) (restore func()) {
	previous := catalogArch
	catalogArch = goarch
	return func() { catalogArch = previous }
}

// dpkgArchitecture maps a Go architecture to its Debian architecture name.
func dpkgArchitecture(goarch string) string {
	switch goarch {
	case "arm":
		return "armhf"
	case "386":
		return "i386"
	case "mips64le":
		return "mips64el"
	case "mipsle":
		return "mipsel"
	default:
		return goarch
	}
}

// withArchitecture replaces the architecture placeholder in APT source lines,
// so APT receives a real arch= value instead of skipping the repository.
func (config OSConfig) withArchitecture(goarch string) OSConfig {
	if len(config.AptSources) == 0 {
		return config
	}
	arch := dpkgArchitecture(goarch)
	sources := make([]AptSource, len(config.AptSources))
	for i, source := range config.AptSources {
		source.SourceRepo = strings.ReplaceAll(source.SourceRepo, ArchitecturePlaceholder, arch)
		sources[i] = source
	}
	config.AptSources = sources
	return config
}

// withBrewSelection turns the legacy brew_cask flag into the typed --cask
// option, so installation dispatch cannot drop the Cask selection.
func (config OSConfig) withBrewSelection() OSConfig {
	if config.InstallMethod != "brew" || !config.BrewCask {
		return config
	}
	for _, option := range config.Options {
		if option == "--cask" || option == "--formula" {
			return config
		}
	}
	for _, token := range strings.Fields(config.InstallCommand) {
		if token == "--cask" || token == "--formula" {
			return config
		}
	}
	config.Options = append(append([]string{}, config.Options...), "--cask")
	return config
}

func (app *CrossPlatformApp) selectOSConfig() OSConfig {
	// Check if all_platforms is defined (cross-platform tools like mise)
	if app.AllPlatforms.InstallMethod != "" {
		return app.AllPlatforms
	}

	// Return OS-specific config
	switch catalogOS {
	case "linux":
		if app.selectedChannel != "" || len(app.Linux.PlatformRequirements) == 0 {
			return app.Linux
		}
		return app.LinuxConfigForPlatform(currentCatalogPlatform())
	case "darwin":
		return app.MacOS
	case "windows":
		return app.Windows
	default:
		return OSConfig{} // Empty config for unsupported OS
	}
}

// LinuxConfigForDistribution selects a Linux configuration without a known version.
// Version-constrained requirements need LinuxConfigForPlatform to establish a match.
func (app *CrossPlatformApp) LinuxConfigForDistribution(distribution string, like ...string) OSConfig {
	return app.LinuxConfigForPlatform(platform.DetectionResult{
		Distribution: distribution, DistributionLike: like, Architecture: runtime.GOARCH,
	})
}

// LinuxConfigForPlatform preserves the primary unless its requirements do not match.
func (app *CrossPlatformApp) LinuxConfigForPlatform(detected platform.DetectionResult) OSConfig {
	if len(app.Linux.PlatformRequirements) == 0 {
		return app.Linux
	}
	if app.Linux.matchesLinuxPlatform(detected) {
		return app.Linux
	}
	// Exact ID wins over ID_LIKE; os-release orders related IDs by proximity.
	for _, id := range linuxRequirementIDs(detected) {
		for _, alternative := range app.Linux.Alternatives {
			if alternative.matchesRequirement(id, detected) {
				return alternative
			}
		}
	}
	return app.Linux
}

// linuxRequirementIDs lists the IDs a Linux requirement may name, nearest first:
// the detected ID, its os-release ID_LIKE parents, then generic "linux".
func linuxRequirementIDs(detected platform.DetectionResult) []string {
	ids := append([]string{detected.Distribution}, detected.DistributionLike...)
	return append(ids, "linux")
}

// matchesLinuxPlatform reports whether any requirement matches the detected
// distribution (or an ID_LIKE parent), version and architecture.
func (config OSConfig) matchesLinuxPlatform(detected platform.DetectionResult) bool {
	for _, id := range linuxRequirementIDs(detected) {
		if config.matchesRequirement(id, detected) {
			return true
		}
	}
	return false
}

// matchesRequirement reports whether a requirement names id and admits the
// detected version and architecture.
func (config OSConfig) matchesRequirement(id string, detected platform.DetectionResult) bool {
	if id == "" {
		return false
	}
	for _, requirement := range config.PlatformRequirements {
		if requirement.OS != id || (requirement.Arch != "" && catalogArchitecture(requirement.Arch) != catalogArchitecture(detected.Architecture)) {
			continue
		}
		if requirement.Version != "" {
			version, err := semver.NewVersion(detected.Version)
			if err != nil {
				continue
			}
			constraint := requirement.Version
			if strings.HasSuffix(constraint, "+") {
				constraint = ">=" + strings.TrimSuffix(constraint, "+")
			}
			required, err := semver.NewConstraint(constraint)
			if err != nil || !required.Check(version) {
				continue
			}
		}
		return true
	}
	return false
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

// IsArchitectureSupported reports whether config allows arch. When no platform
// requirement declares an arch constraint (or any requirement leaves arch
// empty), the config is architecture-independent.
func (config OSConfig) IsArchitectureSupported(arch string) bool {
	if len(config.PlatformRequirements) == 0 || arch == "" {
		return true
	}
	target := catalogArchitecture(arch)
	for _, req := range config.PlatformRequirements {
		if req.Arch == "" {
			return true
		}
		if catalogArchitecture(req.Arch) == target {
			return true
		}
	}
	return false
}

// SupportedArchitectures returns the deduplicated normalized architectures
// declared in PlatformRequirements, or nil when any requirement is
// architecture-independent.
func (config OSConfig) SupportedArchitectures() []string {
	if len(config.PlatformRequirements) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(config.PlatformRequirements))
	var arches []string
	for _, req := range config.PlatformRequirements {
		if req.Arch == "" {
			return nil
		}
		arch := catalogArchitecture(req.Arch)
		if !seen[arch] {
			seen[arch] = true
			arches = append(arches, arch)
		}
	}
	return arches
}

// IsSupported checks if the app is supported on the current platform
func (app *CrossPlatformApp) IsSupported() bool {
	config := app.GetOSConfig()
	if config.InstallMethod == "" {
		return false
	}
	if catalogOS == "linux" && !config.IsArchitectureSupported(catalogArch) {
		return false
	}
	return true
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

// IsPlatformSupported reports whether the detected platform meets the
// requirements. On Linux, each requirement is checked against the detected
// distribution and its ID_LIKE parents, version and architecture, so an Arch
// rule never matches Debian, Ubuntu or Fedora.
func (config *OSConfig) IsPlatformSupported() bool {
	return config.meetsPlatformRequirements()
}

// GetBestOSConfig returns the best matching OS configuration based on platform requirements
func (app *CrossPlatformApp) GetBestOSConfig() OSConfig {
	// First try the default OS config
	defaultConfig := app.GetOSConfig()
	if defaultConfig.IsPlatformSupported() {
		return defaultConfig
	}

	// Check alternatives for platform-specific matches
	for _, alt := range defaultConfig.Alternatives {
		if alt.IsPlatformSupported() {
			return alt
		}
	}

	// Return default if no better match found
	return defaultConfig
}

// Validate checks if the CrossPlatformApp configuration is valid
func (app *CrossPlatformApp) Validate() error {
	for _, config := range []OSConfig{app.AllPlatforms, app.Linux, app.MacOS, app.Windows} {
		if err := config.ValidateShellActions(); err != nil {
			return err
		}
	}
	if app.Name == "" {
		return fmt.Errorf("app name is required")
	}

	if !app.IsSupported() {
		return fmt.Errorf("app %s is not supported on %s", app.Name, catalogOS)
	}

	osConfig := app.GetOSConfig()
	if osConfig.InstallMethod == "" {
		return fmt.Errorf("install method is required for app %s on %s", app.Name, catalogOS)
	}

	return nil
}

// ToLegacyAppConfig converts a CrossPlatformApp to the legacy AppConfig format
func (app *CrossPlatformApp) ToLegacyAppConfig() AppConfig {
	osConfig := app.GetOSConfig()

	return AppConfig{
		BaseConfig: BaseConfig{
			Name:        app.Name,
			Description: app.Description,
			Category:    app.Category,
		},
		Default:            app.Default,
		Channel:            osConfig.ChannelName(),
		InstallMethod:      osConfig.InstallMethod,
		InstallCommand:     osConfig.InstallCommand,
		InstallScope:       osConfig.InstallScope,
		SelfUpdating:       osConfig.SelfUpdating,
		Packages:           osConfig.Packages,
		Options:            osConfig.Options,
		UninstallCommand:   osConfig.UninstallCommand,
		Dependencies:       osConfig.Dependencies,
		PreInstall:         osConfig.PreInstall,
		PostInstall:        osConfig.PostInstall,
		ConfigFiles:        osConfig.ConfigFiles,
		AptSources:         osConfig.AptSources,
		CleanupFiles:       osConfig.CleanupFiles,
		Conflicts:          osConfig.Conflicts,
		DownloadURL:        osConfig.DownloadURL,
		Verification:       osConfig.Verification,
		InstallDir:         osConfig.Destination,
		InstalledBinary:    osConfig.InstalledBinary,
		SystemRequirements: osConfig.SystemRequirements,
	}
}

// SystemRequirements defines system-level requirements for an application
type SystemRequirements struct {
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
