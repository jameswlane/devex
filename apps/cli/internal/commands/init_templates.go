package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/fatih/color"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// TemplateSelectionModel represents the TUI state for template selection
type TemplateSelectionModel struct {
	templates   []templates.Template
	cursor      int
	selected    map[int]bool
	choice      *templates.Template
	quitting    bool
	width       int
	height      int
	showDetails bool
}

var (
	templateTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#FAFAFA")).
				Background(lipgloss.Color("#7D56F4")).
				Padding(0, 1)

	templateItemStyle = lipgloss.NewStyle().
				PaddingLeft(4)

	selectedTemplateStyle = lipgloss.NewStyle().
				PaddingLeft(2).
				Foreground(lipgloss.Color("#7D56F4")).
				Bold(true)

	templateHelpStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#626262"))
)

// NewTemplateSelectionModel creates a new template selection model
func NewTemplateSelectionModel(templatesManager *templates.TemplateManager) (*TemplateSelectionModel, error) {
	availableTemplates, err := templatesManager.GetAvailableTemplates()
	if err != nil {
		return nil, fmt.Errorf("failed to load templates: %w", err)
	}

	// Sort templates by category and then by name
	sort.Slice(availableTemplates, func(i, j int) bool {
		if availableTemplates[i].Metadata.Category == availableTemplates[j].Metadata.Category {
			return availableTemplates[i].Metadata.Name < availableTemplates[j].Metadata.Name
		}
		return availableTemplates[i].Metadata.Category < availableTemplates[j].Metadata.Category
	})

	return &TemplateSelectionModel{
		templates: availableTemplates,
		selected:  make(map[int]bool),
	}, nil
}

func (m TemplateSelectionModel) Init() tea.Cmd {
	return nil
}

func (m TemplateSelectionModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			m.quitting = true
			return m, tea.Quit

		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}

		case "down", "j":
			if m.cursor < len(m.templates)-1 {
				m.cursor++
			}

		case "enter", " ":
			// Select template and exit
			if m.cursor >= 0 && m.cursor < len(m.templates) {
				m.choice = &m.templates[m.cursor]
				return m, tea.Quit
			}

		case "d":
			m.showDetails = !m.showDetails

		case "?", "h":
			// Show help (for future enhancement)
		}
	}

	return m, nil
}

func (m TemplateSelectionModel) View() string {
	if m.quitting {
		return "Template selection cancelled.\n"
	}

	if m.choice != nil {
		return fmt.Sprintf("Selected template: %s\n", m.choice.Metadata.Name)
	}

	s := templateTitleStyle.Render("📋 DevEx Template Selection") + "\n\n"
	s += "Choose a development environment template:\n\n"

	// Group templates by category
	categories := make(map[string][]templates.Template)
	for _, template := range m.templates {
		categories[template.Metadata.Category] = append(categories[template.Metadata.Category], template)
	}

	currentIndex := 0
	titleCase := cases.Title(language.English)
	for category, categoryTemplates := range categories {
		s += fmt.Sprintf("  %s:\n", titleCase.String(category))

		for _, template := range categoryTemplates {
			cursor := " "
			if currentIndex == m.cursor {
				cursor = ">"
				s += selectedTemplateStyle.Render(fmt.Sprintf("  %s %s %s - %s",
					cursor, template.Metadata.Icon, template.Metadata.Name, template.Metadata.Description))
			} else {
				s += templateItemStyle.Render(fmt.Sprintf("  %s %s %s - %s",
					cursor, template.Metadata.Icon, template.Metadata.Name, template.Metadata.Description))
			}

			// Show additional details for selected template
			if currentIndex == m.cursor && m.showDetails {
				details := fmt.Sprintf("\n    Difficulty: %s | Time: %s | Platforms: %s",
					template.Metadata.Difficulty,
					template.Metadata.EstimatedTime,
					strings.Join(template.Metadata.Platforms, ", "))
				s += templateHelpStyle.Render(details)
			}

			s += "\n"
			currentIndex++
		}
		s += "\n"
	}

	// Help text
	help := "\n" + templateHelpStyle.Render("↑/↓: navigate • enter: select • d: toggle details • q: quit")
	s += help

	return s
}

// runInteractiveInitWithTemplates runs the enhanced template-based init
func runInteractiveInitWithTemplates(ctx context.Context, settings config.CrossPlatformSettings, repo types.Repository, force bool) error {
	// Initialize template manager
	templateManager := templates.NewTemplateManager(settings.HomeDir)

	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	fmt.Println(cyan("\n🚀 DevEx Configuration Wizard v2.0"))
	fmt.Println("Create a personalized development environment with professional templates.")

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

	// Platform detection
	fmt.Println(cyan("\n📍 Platform Detection"))
	p := platform.DetectPlatform()
	fmt.Printf("  OS: %s\n", green(p.OS))
	if p.Distribution != "" {
		fmt.Printf("  Distribution: %s %s\n", green(p.Distribution), p.Version)
	}
	fmt.Printf("  Architecture: %s\n", green(p.Architecture))
	if p.DesktopEnv != "" {
		fmt.Printf("  Desktop: %s\n", green(p.DesktopEnv))
	}

	// Template selection mode choice
	fmt.Println(cyan("\n🎯 Template Selection Mode"))
	fmt.Println("How would you like to select your template?")
	fmt.Println("  1. Interactive TUI (recommended)")
	fmt.Println("  2. Simple list selection")
	answer, err := askInit(ctx, "\nChoose mode (1-2): ")
	if err != nil {
		return err
	}
	modeChoice, err := strconv.Atoi(answer)
	if err != nil {
		// Default to interactive TUI when the answer isn't a number
		modeChoice = 1
	}

	var selectedTemplate *templates.Template

	if modeChoice == 1 {
		// Use TUI for template selection
		selectedTemplate, err = selectTemplateWithTUI(ctx, templateManager)
		if err != nil {
			return fmt.Errorf("template selection failed: %w", err)
		}
	} else {
		// Use simple list selection
		selectedTemplate, err = selectTemplateFromList(ctx, templateManager, yellow, cyan)
		if err != nil {
			return fmt.Errorf("template selection failed: %w", err)
		}
	}

	if selectedTemplate == nil {
		fmt.Println("No template selected. Exiting.")
		return nil
	}

	fmt.Printf("\n%s Selected template: %s %s\n",
		green("✅"), selectedTemplate.Metadata.Icon, selectedTemplate.Metadata.Name)
	fmt.Printf("Description: %s\n", selectedTemplate.Metadata.Description)
	fmt.Printf("Estimated setup time: %s\n", selectedTemplate.Metadata.EstimatedTime)

	// Ask for customizations
	fmt.Println(cyan("\n⚙️ Template Customization"))
	customize, err := askInitYesNo(ctx, "Would you like to customize the template? (y/N): ", false)
	if err != nil {
		return err
	}

	// Apply template with optional customizations
	if err := applyTemplate(ctx, *selectedTemplate, settings, p, customize, force, green, yellow, cyan); err != nil {
		return fmt.Errorf("failed to apply template: %w", err)
	}

	fmt.Println(green("\n🎉 Configuration created successfully!"))
	fmt.Printf("Configuration saved to: %s\n", settings.GetConfigDir())
	fmt.Println("\nNext steps:")
	fmt.Println("  1. Review your configuration files:")
	fmt.Println("     devex config show")
	fmt.Println("  2. Install selected applications:")
	fmt.Println("     devex install")
	fmt.Println("  3. Apply system settings:")
	fmt.Println("     devex system")

	return nil
}

// selectTemplateWithTUI uses the TUI for template selection
func selectTemplateWithTUI(ctx context.Context, templateManager *templates.TemplateManager) (*templates.Template, error) {
	model, err := NewTemplateSelectionModel(templateManager)
	if err != nil {
		return nil, err
	}

	// ctx already ends on SIGINT and SIGTERM. Bubble Tea's own handler would turn
	// SIGTERM into a normal quit.
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(ctx), tea.WithoutSignalHandler())
	finalModel, err := p.Run()
	if err != nil {
		return nil, fmt.Errorf("TUI failed: %w", err)
	}

	if m, ok := finalModel.(TemplateSelectionModel); ok {
		return m.choice, nil
	}

	return nil, fmt.Errorf("unexpected model type")
}

// selectTemplateFromList uses simple list selection
func selectTemplateFromList(ctx context.Context, templateManager *templates.TemplateManager, yellow, cyan func(...interface{}) string) (*templates.Template, error) {
	availableTemplates, err := templateManager.GetAvailableTemplates()
	if err != nil {
		return nil, err
	}

	fmt.Println(cyan("\n📋 Available Templates"))
	fmt.Println("Choose a template that best matches your needs:")

	// Group and display templates
	categories := make(map[string][]templates.Template)
	for _, template := range availableTemplates {
		categories[template.Metadata.Category] = append(categories[template.Metadata.Category], template)
	}

	templateIndex := 1
	indexToTemplate := make(map[int]templates.Template)
	titleCase := cases.Title(language.English)

	for category, categoryTemplates := range categories {
		fmt.Printf("\n  %s:\n", titleCase.String(category))
		for _, template := range categoryTemplates {
			fmt.Printf("    %d. %s %s - %s\n",
				templateIndex, template.Metadata.Icon, yellow(template.Metadata.Name), template.Metadata.Description)
			fmt.Printf("       Difficulty: %s | Time: %s\n",
				template.Metadata.Difficulty, template.Metadata.EstimatedTime)
			indexToTemplate[templateIndex] = template
			templateIndex++
		}
	}

	answer, err := askInit(ctx, fmt.Sprintf("\nSelect template (1-%d): ", len(availableTemplates)))
	if err != nil {
		return nil, err
	}
	choice, err := strconv.Atoi(answer)
	if err != nil {
		return nil, fmt.Errorf("invalid input: %w", err)
	}

	if choice < 1 || choice > len(availableTemplates) {
		return nil, fmt.Errorf("invalid choice: %d", choice)
	}

	selectedTemplate := indexToTemplate[choice]
	return &selectedTemplate, nil
}

// applyTemplate applies the selected template to create configuration
func applyTemplate(ctx context.Context, template templates.Template, settings config.CrossPlatformSettings, platformInfo platform.DetectionResult, customize, force bool, green, yellow, cyan func(...interface{}) string) error {
	configDir := settings.GetConfigDir()

	// Customize template if requested, before writing anything
	if customize {
		if err := customizeTemplate(ctx, &template, yellow, cyan); err != nil {
			return fmt.Errorf("template customization failed: %w", err)
		}
	}

	// Create config directory if it doesn't exist
	if err := homeowner.MkdirAll(configDir, 0750); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Generate configuration files from template
	if err := generateConfigFromTemplate(template, configDir, platformInfo, force); err != nil {
		return fmt.Errorf("failed to generate configuration: %w", err)
	}

	return nil
}

// customizeTemplate allows user to customize the template
func customizeTemplate(ctx context.Context, template *templates.Template, yellow, cyan func(...interface{}) string) error {
	fmt.Println(cyan("\n🔧 Template Customization"))

	// Shell customization
	fmt.Printf("Current shell: %s\n", template.Environment.Shell)
	change, err := askInitYesNo(ctx, "Change shell? (y/N): ", false)
	if err != nil {
		return err
	}
	if change {
		if template.Environment.Shell, err = askInit(ctx, "Enter shell (bash/zsh/fish): "); err != nil {
			return err
		}
	}

	// Editor customization
	fmt.Printf("Current editor: %s\n", template.Environment.Editor)
	if change, err = askInitYesNo(ctx, "Change editor? (y/N): ", false); err != nil {
		return err
	}
	if change {
		if template.Environment.Editor, err = askInit(ctx, "Enter editor (vim/vscode/nano/emacs): "); err != nil {
			return err
		}
	}

	// Applications customization
	fmt.Println("\nWould you like to modify the application selection?")
	fmt.Printf("Current applications (%d): ", len(template.Applications))
	for i, app := range template.Applications {
		if i > 0 {
			fmt.Print(", ")
		}
		fmt.Print(app.Name)
	}
	fmt.Println()

	if change, err = askInitYesNo(ctx, "Modify applications? (y/N): ", false); err != nil {
		return err
	}
	if change {
		// Simple app customization - for now just ask about defaults
		includeOptional, err := askInitYesNo(ctx, "Include optional applications? (Y/n): ", true)
		if err != nil {
			return err
		}

		for i := range template.Applications {
			if !template.Applications[i].Default {
				template.Applications[i].Default = includeOptional
			}
		}
	}

	return nil
}

// generateConfigFromTemplate creates configuration files from template
func generateConfigFromTemplate(template templates.Template, configDir string, platformInfo platform.DetectionResult, force bool) error {
	claims := configPathClaims{}
	for _, app := range template.Applications {
		path, err := applicationConfigPath(configDir, "applications", app.Category, app.Name)
		if err != nil {
			return err
		}
		if err := claims.claim(configDir, path, app.Name); err != nil {
			return err
		}
	}
	writeDefaults := config.WriteDefaultConfig
	if force {
		writeDefaults = config.OverwriteDefaultConfig
	}
	if err := writeDefaults(configDir); err != nil {
		return fmt.Errorf("failed to create default configuration: %w", err)
	}
	if !template.Metadata.Additive {
		if err := os.RemoveAll(filepath.Join(configDir, "applications")); err != nil {
			return fmt.Errorf("failed to replace default applications: %w", err)
		}
	}

	if err := createApplicationsConfig(template, configDir); err != nil {
		return fmt.Errorf("failed to create applications config: %w", err)
	}
	if err := createEnvironmentConfig(template, configDir); err != nil {
		return fmt.Errorf("failed to create environment config: %w", err)
	}
	if err := createSystemConfig(template, configDir); err != nil {
		return fmt.Errorf("failed to create system config: %w", err)
	}
	if template.Desktop != nil && platformInfo.DesktopEnv != "" {
		if err := createDesktopConfig(template, configDir, platformInfo); err != nil {
			return fmt.Errorf("failed to create desktop config: %w", err)
		}
	}
	if err := createMetadataConfig(template, configDir, platformInfo); err != nil {
		return fmt.Errorf("failed to create metadata config: %w", err)
	}

	return nil
}

func createApplicationsConfig(template templates.Template, configDir string) error {
	header := fmt.Sprintf("# DevEx Application Configuration\n# Generated from template: %s\n# %s\n\n",
		template.Metadata.Name, template.Metadata.Description)
	for _, app := range template.Applications {
		path, err := applicationConfigPath(configDir, "applications", app.Category, app.Name)
		if err != nil {
			return err
		}
		if err := writeYAMLConfig(config.CrossPlatformAppFromLegacy(app), path, header); err != nil {
			return err
		}
	}
	return nil
}

func createEnvironmentConfig(template templates.Template, configDir string) error {
	return writeYAMLConfig(template.Environment, filepath.Join(configDir, "environments", "preferences.yaml"),
		fmt.Sprintf("# DevEx Environment Configuration\n# Generated from template: %s\n\n",
			template.Metadata.Name))
}

func createSystemConfig(template templates.Template, configDir string) error {
	if err := writeYAMLConfig(template.System, filepath.Join(configDir, "system", "template.yaml"),
		fmt.Sprintf("# DevEx System Configuration\n# Generated from template: %s\n\n",
			template.Metadata.Name)); err != nil {
		return err
	}
	if template.System.GlobalTheme != "" {
		return writeYAMLConfig(map[string]string{"global_theme": template.System.GlobalTheme},
			filepath.Join(configDir, "system", "global.yaml"), "")
	}
	return nil
}

func createDesktopConfig(template templates.Template, configDir string, platformInfo platform.DetectionResult) error {
	if template.Desktop == nil {
		return nil
	}

	desktopConfig := config.DesktopEnvConfig{}
	for _, name := range template.Desktop.Themes {
		desktopConfig.Themes = append(desktopConfig.Themes, types.Theme{Name: name})
	}
	for _, id := range template.Desktop.Extensions {
		desktopConfig.Extensions = append(desktopConfig.Extensions, types.GnomeExtension{ID: id})
	}
	path := filepath.Join(configDir, "desktop", configurationPathPart(platformInfo.DesktopEnv), "template.yaml")
	return writeYAMLConfig(desktopConfig, path,
		fmt.Sprintf("# DevEx Desktop Configuration\n# Generated from template: %s\n# Desktop Environment: %s\n\n",
			template.Metadata.Name, platformInfo.DesktopEnv))
}

func applicationConfigPath(configDir, directory, category, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("application name is required")
	}
	if strings.TrimSpace(category) == "" {
		category = "development"
	}
	categoryPart := configurationPathPart(category)
	namePart := configurationPathPart(name)
	if categoryPart == "" || namePart == "" {
		return "", fmt.Errorf("application %q needs an alphanumeric name and category", name)
	}
	return filepath.Join(configDir, directory, categoryPart, namePart+".yaml"), nil
}

// configPathClaims records which name each configuration file is written for.
// Names that differ only in punctuation, such as C++ and C#, share a path.
type configPathClaims map[string]string

// claim fails when path, below configDir, already belongs to another name.
func (c configPathClaims) claim(configDir, path, name string) error {
	if owner, taken := c[path]; taken && !strings.EqualFold(owner, name) {
		relative, err := filepath.Rel(configDir, path)
		if err != nil {
			relative = path
		}
		return fmt.Errorf("%q and %q would both be saved as %s; rename one of them, then retry", owner, name, filepath.ToSlash(relative))
	}
	c[path] = name
	return nil
}

func configurationPathPart(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var result strings.Builder
	lastDash := false
	for _, char := range value {
		valid := char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '_' || char == '-'
		if valid {
			result.WriteRune(char)
			lastDash = false
			continue
		}
		if !lastDash && result.Len() > 0 {
			result.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(result.String(), "-")
}

// createMetadataConfig creates the devex.yaml metadata file
func createMetadataConfig(template templates.Template, configDir string, platformInfo platform.DetectionResult) error {
	metadata := struct {
		Template templates.TemplateMetadata `yaml:"template"`
		Platform platform.DetectionResult   `yaml:"platform"`
		Created  string                     `yaml:"created"`
	}{
		Template: template.Metadata,
		Platform: platformInfo,
		Created:  os.Getenv("USER"), // Simple user info
	}

	return writeYAMLConfig(metadata, filepath.Join(configDir, "devex.yaml"),
		fmt.Sprintf("# DevEx Configuration Metadata\n# Generated from template: %s\n\n",
			template.Metadata.Name))
}

// writeYAMLConfig writes a YAML configuration file with header
func writeYAMLConfig(config interface{}, path, header string) error {
	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	if err := homeowner.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	content := header + string(data)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}
