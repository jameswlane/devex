package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/help"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

// InitConfig represents the configuration created by init command
type InitConfig struct {
	Profile      string             `yaml:"profile"`
	Template     string             `yaml:"template,omitempty"`
	Platform     PlatformConfig     `yaml:"platform"`
	Applications ApplicationsConfig `yaml:"applications"`
	Environment  EnvironmentConfig  `yaml:"environment"`
	System       SystemConfig       `yaml:"system"`
	Desktop      DesktopConfig      `yaml:"desktop,omitempty"`
	// Stack is written to the user config.yaml, where install reads it.
	Stack channels.Stack `yaml:"stack,omitempty"`
}

// PlatformConfig represents platform detection results
type PlatformConfig struct {
	OS           string `yaml:"os"`
	Distribution string `yaml:"distribution,omitempty"`
	Version      string `yaml:"version,omitempty"`
	Architecture string `yaml:"architecture"`
	Desktop      string `yaml:"desktop_environment,omitempty"`
}

// ApplicationsConfig represents application preferences
type ApplicationsConfig struct {
	Categories []string `yaml:"categories"`
	Defaults   bool     `yaml:"install_defaults"`
	Custom     []string `yaml:"custom_apps,omitempty"`
}

// EnvironmentConfig represents environment preferences
type EnvironmentConfig struct {
	Languages []string `yaml:"languages"`
	Shell     string   `yaml:"shell"`
	Editor    string   `yaml:"editor"`
}

// SystemConfig represents system preferences
type SystemConfig struct {
	GitConfig   bool   `yaml:"configure_git"`
	SSHConfig   bool   `yaml:"configure_ssh"`
	GlobalTheme string `yaml:"global_theme,omitempty"`
}

// DesktopConfig represents desktop environment preferences
type DesktopConfig struct {
	Environment string   `yaml:"environment"`
	Themes      []string `yaml:"themes,omitempty"`
	Extensions  []string `yaml:"extensions,omitempty"`
}

// ProfileTemplate represents a pre-configured profile
type ProfileTemplate struct {
	Name        string
	Description string
	Categories  []string
	Languages   []string
	Tools       []string
	// Template is the lifecycle template that installs this profile. It is set
	// for profiles built from template metadata (see availableProfiles).
	Template string
	// Stack picks install providers by app role for this profile.
	Stack channels.Stack
}

// officialStack installs runtimes through mise and everything else through
// the vendor-documented option.
var officialStack = channels.Stack{
	Roles:   map[string]string{"runtimes": "mise"},
	Default: []string{channels.SelectorOfficial},
}

// profileTemplates are the profiles that have no lifecycle template. DevOps,
// data science, mobile and game development profiles come from the lifecycle
// templates marked init_profile (see availableProfiles), so their tool lists
// live in one place.
var profileTemplates = []ProfileTemplate{
	{
		Name:        "full-stack",
		Description: "Full-stack web development with Node.js, Python, and databases",
		Categories:  []string{"development", "database", "container"},
		Languages:   []string{"node", "python", "go"},
		Tools:       []string{"docker", "git", "vscode", "postgresql", "redis"},
		Stack:       officialStack,
	},
	{
		Name:        "backend",
		Description: "Backend development with Go, databases, and containers",
		Categories:  []string{"development", "database", "container"},
		Languages:   []string{"go", "python", "rust"},
		Tools:       []string{"docker", "git", "postgresql", "redis", "rabbitmq"},
		Stack:       officialStack,
	},
	{
		Name:        "frontend",
		Description: "Frontend development with Node.js and modern web tools",
		Categories:  []string{"development", "browser"},
		Languages:   []string{"node", "typescript"},
		Tools:       []string{"git", "vscode", "chrome", "firefox-developer"},
		Stack:       officialStack,
	},
	{
		Name:        "minimal",
		Description: "Minimal setup with just essential tools",
		Categories:  []string{"development"},
		Languages:   []string{},
		Tools:       []string{"git", "vim"},
		Stack:       channels.Stack{Default: []string{channels.SelectorOfficial}},
	},
	{
		Name:        "custom",
		Description: "Create your own custom configuration",
		Categories:  []string{},
		Languages:   []string{},
		Tools:       []string{},
	},
}

var initHasTerminal = hasInteractiveTerminal

func checkInitTerminal(cmd *cobra.Command) error {
	validate, _ := cmd.Flags().GetBool("validate")
	export, _ := cmd.Flags().GetBool("export")
	importFile, _ := cmd.Flags().GetString("import")
	profile, _ := cmd.Flags().GetString("profile")
	if validate || export || importFile != "" || (profile != "" && profile != "custom") {
		return nil
	}
	interactive, _ := cmd.Flags().GetBool("interactive")
	if !interactive || !interaction.IsInteractiveMode() || !initHasTerminal(cmd) {
		return initNeedsAnswersError(profile)
	}
	return nil
}

// NewInitCmd creates a new init command
func NewInitCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var (
		interactive  bool
		profile      string
		force        bool
		validate     bool
		export       bool
		importFile   string
		useTemplates bool
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize or validate DevEx configuration",
		Long: `Initialize a new DevEx configuration or validate an existing one.

This command helps you:
  • Create a personalized configuration based on your needs
  • Validate existing configuration files
  • Import/export configurations for sharing
  • Set up profile-based configurations (full-stack, backend, frontend, etc.)

Examples:
  # Interactive configuration wizard
  devex init
  
  # Use a predefined profile; this asks nothing, so it also works in scripts
  devex init --profile full-stack
  
  # Validate existing configuration
  devex init --validate
  
  # Export current configuration
  devex init --export > my-config.yaml
  
  # Import configuration from file
  devex init --import team-config.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if validate {
				return validateConfigurationFiles(cmd.Context(), cmd.OutOrStdout(), settings, false, "table")
			}

			if export {
				// The file is for other machines too.
				shared, err := config.WithoutMachineTier(cmd.Context(), settings)
				if err != nil {
					return err
				}
				return exportInitConfiguration(cmd.OutOrStdout(), shared)
			}

			if importFile != "" {
				return importInitConfiguration(importFile, settings, force)
			}

			if profile != "" && profile != "custom" {
				return initWithProfile(cmd.Context(), profile, settings, repo, force)
			}

			// Everything below asks questions.
			if err := checkInitTerminal(cmd); err != nil {
				return err
			}

			// Use new template system if requested
			if useTemplates {
				return runInteractiveInitWithTemplates(cmd.Context(), settings, repo, force)
			}

			// Default to interactive mode
			return runInteractiveInit(cmd.Context(), settings, repo, force)
		},
	}

	cmd.Flags().BoolVarP(&interactive, "interactive", "i", true, "Ask questions; with --interactive=false, pass --profile, --import, --export or --validate")
	cmd.Flags().StringVarP(&profile, "profile", "p", "", "Use a predefined profile (full-stack, backend, frontend, minimal, or a lifecycle template profile: data-science, devops, game-development, mobile)")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Overwrite existing configuration")
	cmd.Flags().BoolVar(&validate, "validate", false, "Validate existing configuration")
	cmd.Flags().BoolVar(&export, "export", false, "Export current configuration")
	cmd.Flags().StringVar(&importFile, "import", "", "Import configuration from file")
	cmd.Flags().BoolVarP(&useTemplates, "templates", "t", false, "Use the new template system (recommended)")

	// Add contextual help integration
	AddContextualHelp(cmd, help.ContextGettingStarted, "init")

	return cmd
}

// initNeedsAnswersError reports that init would have to ask questions in a mode
// that never asks any, and names the flags that work there.
func initNeedsAnswersError(profile string) error {
	if profile != "" {
		return fmt.Errorf("the %s profile asks questions, which non-interactive mode doesn't allow; pass another profile (for example --profile minimal), --import <file>, --export or --validate", profile)
	}
	return errors.New("init asks questions, which non-interactive mode doesn't allow; pass --profile <name> (for example --profile minimal), --import <file>, --export or --validate")
}

// askInit asks one of the init wizard's questions. Without an answer it fails,
// so init never writes a configuration nobody chose.
func askInit(ctx context.Context, question string) (string, error) {
	fmt.Print(question)
	answer, err := readLine(ctx, os.Stdin)
	if errors.Is(err, io.EOF) {
		return "", errors.New("input ended before init had every answer; no configuration was written. To skip the questions, pass --profile <name> (for example --profile minimal)")
	}
	if err != nil {
		return "", fmt.Errorf("init stopped; no configuration was written: %w", err)
	}
	return answer, nil
}

// askInitYesNo asks a yes/no question; any answer but the opposite one means
// byDefault.
func askInitYesNo(ctx context.Context, question string, byDefault bool) (bool, error) {
	answer, err := askInit(ctx, question)
	if err != nil {
		return false, err
	}
	if byDefault {
		return !strings.EqualFold(answer, "n"), nil
	}
	return strings.EqualFold(answer, "y"), nil
}

// initShellName returns the name of the login shell, or bash when it is unknown,
// as in containers, cron jobs and on Windows.
func initShellName() string {
	shell := utils.GetLoginShell()
	if shell == "" {
		shell = "/bin/bash"
	}
	return filepath.Base(shell)
}

func runInteractiveInit(ctx context.Context, settings config.CrossPlatformSettings, repo types.Repository, force bool) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	fmt.Println(cyan("\n🚀 DevEx Configuration Wizard"))
	fmt.Println("This wizard will help you create a personalized development environment configuration.")

	// Check for existing configuration
	configDir := settings.GetConfigDir()
	if _, err := os.Stat(configDir); !os.IsNotExist(err) && !force {
		fmt.Printf("%s Existing configuration found at %s\n", yellow("⚠️"), configDir)
		overwrite, err := askInitYesNo(ctx, "Do you want to overwrite it? (y/N): ", false)
		if err != nil {
			return err
		}
		if !overwrite {
			fmt.Println("Configuration initialization cancelled.")
			return nil
		}
	}

	config := InitConfig{}

	// Platform detection
	fmt.Println(cyan("\n📍 Platform Detection"))
	p := platform.DetectPlatform()
	config.Platform = PlatformConfig{
		OS:           p.OS,
		Distribution: p.Distribution,
		Version:      p.Version,
		Architecture: p.Architecture,
		Desktop:      p.DesktopEnv,
	}
	fmt.Printf("  OS: %s\n", green(p.OS))
	if p.Distribution != "" {
		fmt.Printf("  Distribution: %s %s\n", green(p.Distribution), p.Version)
	}
	fmt.Printf("  Architecture: %s\n", green(p.Architecture))
	if p.DesktopEnv != "" {
		fmt.Printf("  Desktop: %s\n", green(p.DesktopEnv))
	}

	// Profile selection
	fmt.Println(cyan("\n👤 Profile Selection"))
	fmt.Println("Choose a profile that best matches your needs:")
	profiles := availableProfiles(settings.HomeDir)
	for i, prof := range profiles {
		fmt.Printf("  %d. %s - %s\n", i+1, yellow(prof.Name), prof.Description)
	}
	answer, err := askInit(ctx, fmt.Sprintf("\nSelect profile (1-%d): ", len(profiles)))
	if err != nil {
		return err
	}
	profileChoice, err := strconv.Atoi(answer)
	if err != nil || profileChoice < 1 || profileChoice > len(profiles) {
		profileChoice = len(profiles) // Default to custom
	}

	selectedProfile := profiles[profileChoice-1]
	config.Profile = selectedProfile.Name
	config.Template = selectedProfile.Template
	config.Stack = selectedProfile.Stack

	// If not custom, apply profile defaults
	if selectedProfile.Name != "custom" {
		config.Applications.Categories = selectedProfile.Categories
		config.Environment.Languages = selectedProfile.Languages
		config.Applications.Custom = selectedProfile.Tools
		config.Applications.Defaults = true
	} else {
		// Custom configuration
		fmt.Println(cyan("\n📦 Application Categories"))
		fmt.Println("Which categories of applications do you want to install?")
		categories := []string{"development", "database", "container", "browser", "communication", "productivity"}
		selectedCategories := []string{}

		for _, cat := range categories {
			include, err := askInitYesNo(ctx, fmt.Sprintf("Include %s? (y/N): ", yellow(cat)), false)
			if err != nil {
				return err
			}
			if include {
				selectedCategories = append(selectedCategories, cat)
			}
		}
		config.Applications.Categories = selectedCategories

		// Programming languages
		fmt.Println(cyan("\n🔧 Programming Languages"))
		fmt.Println("Which programming languages do you use?")
		languages := []string{"node", "python", "go", "rust", "java", "ruby", "php", "dotnet"}
		selectedLanguages := []string{}

		for _, lang := range languages {
			include, err := askInitYesNo(ctx, fmt.Sprintf("Install %s? (y/N): ", yellow(lang)), false)
			if err != nil {
				return err
			}
			if include {
				selectedLanguages = append(selectedLanguages, lang)
			}
		}
		config.Environment.Languages = selectedLanguages

		// Install defaults
		config.Applications.Defaults, err = askInitYesNo(ctx, "\nInstall default applications for selected categories? (Y/n): ", true)
		if err != nil {
			return err
		}
	}

	// Shell configuration
	fmt.Println(cyan("\n🐚 Shell Configuration"))
	config.Environment.Shell = initShellName()
	fmt.Printf("Current shell: %s\n", green(config.Environment.Shell))
	changeShell, err := askInitYesNo(ctx, "Change shell? (y/N): ", false)
	if err != nil {
		return err
	}
	if changeShell {
		if config.Environment.Shell, err = askInit(ctx, "Enter shell (bash/zsh/fish): "); err != nil {
			return err
		}
	}

	// Editor preference
	fmt.Println(cyan("\n📝 Editor Preference"))
	if config.Environment.Editor, err = askInit(ctx, "Preferred editor (vim/neovim/vscode/sublime/atom): "); err != nil {
		return err
	}
	if config.Environment.Editor == "" {
		config.Environment.Editor = "vim"
	}

	// System configuration
	fmt.Println(cyan("\n⚙️  System Configuration"))
	if config.System.GitConfig, err = askInitYesNo(ctx, "Configure Git settings? (Y/n): ", true); err != nil {
		return err
	}

	if config.System.SSHConfig, err = askInitYesNo(ctx, "Configure SSH? (Y/n): ", true); err != nil {
		return err
	}

	setTheme, err := askInitYesNo(ctx, "Set a global theme? (y/N): ", false)
	if err != nil {
		return err
	}
	if setTheme {
		if config.System.GlobalTheme, err = askInit(ctx, "Theme name (e.g., 'Tokyo Night', 'Dracula', 'Nord'): "); err != nil {
			return err
		}
	}

	// Desktop environment configuration
	if p.DesktopEnv != "" {
		fmt.Println(cyan("\n🖥️  Desktop Environment"))
		configureDesktop, err := askInitYesNo(ctx, fmt.Sprintf("Configure %s desktop? (Y/n): ", p.DesktopEnv), true)
		if err != nil {
			return err
		}
		if configureDesktop {
			config.Desktop.Environment = p.DesktopEnv

			if strings.ToLower(p.DesktopEnv) == "gnome" {
				installExtensions, err := askInitYesNo(ctx, "Install GNOME extensions? (Y/n): ", true)
				if err != nil {
					return err
				}
				if installExtensions {
					config.Desktop.Extensions = []string{
						"dash-to-dock",
						"blur-my-shell",
						"user-themes",
					}
				}
			}
		}
	}

	// Save configuration
	if err := saveInitConfig(ctx, config, settings, force); err != nil {
		return fmt.Errorf("failed to save configuration: %w", err)
	}
	if dryRunRequested() {
		return nil
	}

	fmt.Println(green("\n✅ Configuration created successfully!"))
	fmt.Printf("Configuration saved to: %s\n", settings.GetConfigDir())
	fmt.Println("\nNext steps:")
	fmt.Println("  1. Review your configuration files")
	fmt.Println("  2. Run 'devex install' to install selected applications")
	fmt.Println("  3. Run 'devex system' to apply system settings")
	printTemplateNextSteps(os.Stdout, selectedProfile)

	return nil
}

func initWithProfile(ctx context.Context, profileName string, settings config.CrossPlatformSettings, repo types.Repository, force bool) error {
	profiles := availableProfiles(settings.HomeDir)
	selectedProfile, found := findProfile(profiles, profileName)
	if !found {
		return fmt.Errorf("unknown profile %q; available profiles: %s", profileName, strings.Join(profileNames(profiles), ", "))
	}

	// Check for existing configuration
	configDir := settings.GetConfigDir()
	if _, err := os.Stat(configDir); !os.IsNotExist(err) && !force {
		return fmt.Errorf("configuration already exists. Use --force to overwrite")
	}

	// Create configuration from profile
	p := platform.DetectPlatform()
	config := InitConfig{
		Profile:  selectedProfile.Name,
		Template: selectedProfile.Template,
		Stack:    selectedProfile.Stack,
		Platform: PlatformConfig{
			OS:           p.OS,
			Distribution: p.Distribution,
			Version:      p.Version,
			Architecture: p.Architecture,
			Desktop:      p.DesktopEnv,
		},
		Applications: ApplicationsConfig{
			Categories: selectedProfile.Categories,
			Defaults:   true,
			Custom:     selectedProfile.Tools,
		},
		Environment: EnvironmentConfig{
			Languages: selectedProfile.Languages,
			Shell:     initShellName(),
			Editor:    "vim",
		},
		System: SystemConfig{
			GitConfig: true,
			SSHConfig: true,
		},
	}

	// Add desktop configuration if applicable
	if p.DesktopEnv != "" {
		config.Desktop = DesktopConfig{
			Environment: p.DesktopEnv,
		}
	}

	// Save configuration
	if err := saveInitConfig(ctx, config, settings, force); err != nil {
		return fmt.Errorf("failed to save configuration: %w", err)
	}
	if dryRunRequested() {
		return nil
	}

	green := color.New(color.FgGreen).SprintFunc()
	fmt.Printf("%s Configuration created with '%s' profile!\n", green("✅"), profileName)
	fmt.Printf("Configuration saved to: %s\n", settings.GetConfigDir())
	printTemplateNextSteps(os.Stdout, selectedProfile)

	return nil
}

func exportInitConfiguration(out io.Writer, settings config.CrossPlatformSettings) error {
	// An initialized home exports empty sections too, so import clears what the
	// user cleared. Without a configuration there is nothing to clear, and an
	// empty section would only remove the shipped defaults on import.
	_, statErr := os.Stat(settings.GetConfigDir())
	initialized := !os.IsNotExist(statErr)
	export := map[string]interface{}{}
	add := func(section, key string, value interface{}, empty bool) {
		if empty && !initialized {
			return
		}
		if key == "" {
			export[section] = value
			return
		}
		entries, ok := export[section].(map[string]interface{})
		if !ok {
			entries = map[string]interface{}{}
			export[section] = entries
		}
		entries[key] = value
	}

	apps := exportedApplications(settings)
	add("applications", "", apps, len(apps) == 0)
	add("environment", "programming_languages", settings.ProgrammingLanguages, len(settings.ProgrammingLanguages) == 0)
	add("environment", "fonts", settings.Fonts, len(settings.Fonts) == 0)
	add("environment", "shell", settings.Shell, len(settings.Shell) == 0)
	add("system", "git", settings.Dotfiles.Git, len(settings.Dotfiles.Git) == 0)
	add("system", "ssh", settings.Dotfiles.SSH, len(settings.Dotfiles.SSH) == 0)
	add("system", "terminal", settings.Dotfiles.Terminal, len(settings.Dotfiles.Terminal) == 0)
	add("system", "global_theme", settings.Dotfiles.GlobalTheme, settings.Dotfiles.GlobalTheme == "")
	for name, desktop := range map[string]config.DesktopEnvConfig{
		"gnome":   settings.DesktopEnvironments.GNOME,
		"kde":     settings.DesktopEnvironments.KDE,
		"macos":   settings.DesktopEnvironments.MacOS,
		"windows": settings.DesktopEnvironments.Windows,
	} {
		add("desktop", name, desktop, len(desktop.Platforms)+len(desktop.Themes)+
			len(desktop.Settings)+len(desktop.Extensions)+len(desktop.Dock) == 0)
	}

	// Marshal to YAML
	data, err := yaml.Marshal(export)
	if err != nil {
		return fmt.Errorf("failed to export configuration: %w", err)
	}

	_, err = out.Write(data)
	return err
}

// exportedApplications omits entries identical to programming_languages or shell
// entries so import does not duplicate them under applications/ and shadow
// later edits under environments/. An application entry that overrides a
// language or shell entry with a different definition is kept.
func exportedApplications(settings config.CrossPlatformSettings) []types.CrossPlatformApp {
	environment := make(map[string]types.CrossPlatformApp)
	for _, app := range settings.ProgrammingLanguages {
		environment[app.Name] = app
	}
	for _, app := range settings.Shell {
		environment[app.Name] = app
	}
	var apps []types.CrossPlatformApp
	for _, app := range settings.GetAllApps() {
		if same, ok := environment[app.Name]; ok && reflect.DeepEqual(same, app) {
			continue
		}
		apps = append(apps, app)
	}
	return apps
}

func importInitConfiguration(file string, settings config.CrossPlatformSettings, force bool) error {
	configDir := settings.GetConfigDir()
	if _, err := os.Stat(configDir); !os.IsNotExist(err) && !force {
		return fmt.Errorf("configuration already exists. Use --force to overwrite")
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("failed to read import file: %w", err)
	}
	var imported map[string]interface{}
	if err := yaml.Unmarshal(data, &imported); err != nil {
		return fmt.Errorf("invalid configuration file: %w", err)
	}
	if err := validateImportCandidate(context.Background(), settings, map[string]interface{}{"configurations": map[string]interface{}{"default": imported}}, force); err != nil {
		return fmt.Errorf("import validation failed: %w", err)
	}
	if dryRunRequested() {
		return previewTree(os.Stdout, configDir, func(dir string) error { return writeInitImport(dir, imported, force) })
	}
	if err := writeInitImport(configDir, imported, force); err != nil {
		return err
	}

	green := color.New(color.FgGreen).SprintFunc()
	fmt.Printf("%s Configuration imported successfully!\n", green("✅"))
	fmt.Printf("Configuration saved to: %s\n", configDir)
	return nil
}

func writeInitImport(configDir string, imported map[string]interface{}, force bool) error {
	writeDefaults := config.WriteDefaultConfig
	if force {
		writeDefaults = config.OverwriteDefaultConfig
	}
	if err := writeDefaults(configDir); err != nil {
		return fmt.Errorf("failed to create default configuration: %w", err)
	}

	if err := clearImportedSections(configDir, imported); err != nil {
		return fmt.Errorf("failed to replace shipped configuration: %w", err)
	}
	// The writer validation used, so import cannot fail on input it accepted.
	for _, section := range []string{"applications", "environment", "system", "desktop"} {
		content, ok := imported[section]
		if !ok {
			continue
		}
		if err := writeImportedConfiguration(configDir, section, content); err != nil {
			return fmt.Errorf("failed to import %s: %w", section, err)
		}
	}
	return nil
}

// clearImportedSections removes the shipped files of the environment and desktop
// sections an init import supplies. Shipped files can have other names than the
// imported ones and load after them, which would undo the import.
// importApplications clears its own directory.
func clearImportedSections(configDir string, imported map[string]interface{}) error {
	var stale []string
	if environment, ok := imported["environment"].(map[string]interface{}); ok {
		for key, directory := range map[string]string{
			"programming_languages": "programming-languages",
			"fonts":                 "fonts",
			"shell":                 "shell",
		} {
			// A shell name is a preference, not a replacement for the shell files.
			if _, list := environment[key].([]interface{}); list {
				stale = append(stale, filepath.Join(configDir, "environments", directory))
			}
		}
	}
	if desktop, ok := imported["desktop"].(map[string]interface{}); ok {
		if environments, wrapped := desktop["desktop_environments"].(map[string]interface{}); wrapped {
			desktop = environments
		}
		for name := range desktop {
			if directory := configurationPathPart(name); directory != "" {
				stale = append(stale, filepath.Join(configDir, "desktop", directory))
			}
		}
	}
	for _, dir := range stale {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

func importApplications(content interface{}, configDir string) error {
	data, err := yaml.Marshal(content)
	if err != nil {
		return err
	}
	apps, err := config.DecodeApplicationConfigs(data)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(configDir, "applications")); err != nil {
		return err
	}
	claims := configPathClaims{}
	for _, app := range apps {
		path, err := applicationConfigPath(configDir, "applications", app.Category, app.Name)
		if err != nil {
			return err
		}
		if err := claims.claim(configDir, path, app.Name); err != nil {
			return err
		}
		if err := writeYAMLConfig(app, path, ""); err != nil {
			return err
		}
	}
	return nil
}

func decodeImportedApplications(data []byte) ([]types.CrossPlatformApp, error) {
	var legacy []types.AppConfig
	if err := yaml.Unmarshal(data, &legacy); err != nil {
		return nil, fmt.Errorf("applications must be a list: %w", err)
	}
	var crossPlatform []types.CrossPlatformApp
	if err := yaml.Unmarshal(data, &crossPlatform); err != nil {
		return nil, fmt.Errorf("invalid applications: %w", err)
	}
	apps := make([]types.CrossPlatformApp, 0, len(legacy))
	for index, app := range legacy {
		converted := config.CrossPlatformAppFromLegacy(app)
		if index < len(crossPlatform) {
			candidate := crossPlatform[index]
			if len(candidate.Install) > 0 {
				converted = candidate
			}
		}
		apps = append(apps, converted)
	}
	return apps, nil
}

func importEnvironment(content interface{}, configDir string) error {
	section, ok := content.(map[string]interface{})
	if !ok {
		return fmt.Errorf("environment must be a mapping")
	}
	claims := configPathClaims{}
	for _, item := range []struct {
		key       string
		directory string
		category  string
	}{
		{key: "programming_languages", directory: "environments/programming-languages"},
		{key: "shell", directory: "environments", category: "shell"},
	} {
		value, exists := section[item.key]
		if !exists {
			continue
		}
		data, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		apps, err := decodeImportedApplications(data)
		if err != nil {
			return fmt.Errorf("%s: %w", item.key, err)
		}
		for _, app := range apps {
			var path string
			if item.category == "" {
				name := configurationPathPart(app.Name)
				if name == "" {
					return fmt.Errorf("application name is required")
				}
				path = filepath.Join(configDir, item.directory, name+".yaml")
			} else {
				path, err = applicationConfigPath(configDir, item.directory, item.category, app.Name)
				if err != nil {
					return err
				}
			}
			if err := claims.claim(configDir, path, app.Name); err != nil {
				return err
			}
			if err := writeYAMLConfig(app, path, ""); err != nil {
				return err
			}
		}
	}
	if value, exists := section["fonts"]; exists {
		data, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		var fonts []types.Font
		if err := yaml.Unmarshal(data, &fonts); err != nil {
			return fmt.Errorf("fonts must be a list: %w", err)
		}
		for _, font := range fonts {
			name := configurationPathPart(font.Name)
			if name == "" {
				return fmt.Errorf("font name is required")
			}
			path := filepath.Join(configDir, "environments", "fonts", name+".yaml")
			if err := claims.claim(configDir, path, font.Name); err != nil {
				return err
			}
			if err := writeYAMLConfig(font, path, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

func importSystem(content interface{}, configDir string) error {
	section, ok := content.(map[string]interface{})
	if !ok {
		return fmt.Errorf("system must be a mapping")
	}
	for _, key := range []string{"git", "ssh", "terminal"} {
		value, exists := section[key]
		if !exists {
			continue
		}
		if err := writeYAMLConfig(value, filepath.Join(configDir, "system", key+".yaml"), ""); err != nil {
			return err
		}
	}
	if value, exists := section["global_theme"]; exists {
		if err := writeYAMLConfig(map[string]interface{}{"global_theme": value}, filepath.Join(configDir, "system", "global.yaml"), ""); err != nil {
			return err
		}
	}
	return nil
}

func importDesktop(content interface{}, configDir string) error {
	section, ok := content.(map[string]interface{})
	if !ok {
		return fmt.Errorf("desktop must be a mapping")
	}
	claims := configPathClaims{}
	for name, value := range section {
		directory := configurationPathPart(name)
		if directory == "" {
			return fmt.Errorf("desktop environment name is required")
		}
		path := filepath.Join(configDir, "desktop", directory, "imported.yaml")
		if err := claims.claim(configDir, path, name); err != nil {
			return err
		}
		if err := writeYAMLConfig(value, path, ""); err != nil {
			return err
		}
	}
	return nil
}

func saveInitConfig(ctx context.Context, config InitConfig, settings config.CrossPlatformSettings, force bool) error {
	if err := validateBeforeInit(ctx, settings, force); err != nil {
		return err
	}
	configDir := settings.GetConfigDir()
	if dryRunRequested() {
		return previewInit(config, settings, force)
	}

	// Create config directory if it doesn't exist
	if err := homeowner.MkdirAll(configDir, 0750); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Create undo operation before initialization
	baseDir := devexpaths.ForHome(settings.HomeDir).Config
	undoManager := undo.NewUndoManager(baseDir)
	release, err := undoManager.LockConfiguration()
	if err != nil {
		return err
	}
	defer release()

	metadata := map[string]interface{}{
		"profile":    config.Profile,
		"platform":   config.Platform.OS,
		"desktop":    config.Platform.Desktop,
		"shell":      config.Environment.Shell,
		"languages":  config.Environment.Languages,
		"categories": config.Applications.Categories,
	}

	undoOp, err := undoManager.RecordOperation("init",
		fmt.Sprintf("Initialized configuration with profile: %s", config.Profile),
		config.Profile,
		metadata)
	if err != nil {
		// Log warning but don't block the operation
		fmt.Fprintf(os.Stderr, "Warning: Failed to record undo operation: %v\n", err)
	}

	if err := writeInitFiles(configDir, config, force); err != nil {
		return err
	}

	if !config.Stack.IsEmpty() {
		if err := channels.SaveStack(settings.HomeDir, config.Stack); err != nil {
			return fmt.Errorf("failed to save the profile's stack: %w", err)
		}
	}

	// Create new version after successful initialization
	vm := version.NewVersionManager(baseDir)
	_, versionErr := vm.UpdateVersion(
		fmt.Sprintf("Initialized configuration with profile: %s", config.Profile),
		[]string{
			fmt.Sprintf("Initialized DevEx with %s profile", config.Profile),
			fmt.Sprintf("Platform: %s", config.Platform.OS),
			fmt.Sprintf("Desktop: %s", config.Platform.Desktop),
			fmt.Sprintf("Shell: %s", config.Environment.Shell),
			fmt.Sprintf("Languages: %v", config.Environment.Languages),
		},
	)
	if versionErr != nil {
		// Log warning but don't fail the operation
		fmt.Fprintf(os.Stderr, "Warning: Failed to create version: %v\n", versionErr)
	}

	// Update undo operation with completion info
	if undoOp != nil {
		if updateErr := undoManager.UpdateOperation(undoOp.ID); updateErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to update undo operation: %v\n", updateErr)
		}
	}

	return nil
}

// writeInitFiles writes the chosen configuration and the default files.
func writeInitFiles(configDir string, config InitConfig, force bool) error {
	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal configuration: %w", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "devex.yaml"), data, 0600); err != nil {
		return fmt.Errorf("failed to write configuration: %w", err)
	}
	if err := createDefaultConfigs(configDir, config, force); err != nil {
		return fmt.Errorf("failed to create default configs: %w", err)
	}
	return nil
}

func previewInit(config InitConfig, settings config.CrossPlatformSettings, force bool) error {
	err := previewTree(os.Stdout, settings.GetConfigDir(), func(dir string) error { return writeInitFiles(dir, config, force) })
	if err != nil {
		return err
	}
	baseDir := devexpaths.ForHome(settings.HomeDir).Config
	if !config.Stack.IsEmpty() {
		fmt.Printf("Would save the profile's stack in %s\n", filepath.Join(baseDir, "config.yaml"))
	}
	fmt.Println("Would record a configuration version and its backup for 'devex undo'")
	return nil
}

func createDefaultConfigs(configDir string, _ InitConfig, force bool) error {
	if force {
		return config.OverwriteDefaultConfig(configDir)
	}
	return config.WriteDefaultConfig(configDir)
}
