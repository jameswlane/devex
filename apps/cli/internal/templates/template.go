package templates

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/assets"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Template represents a development environment template
type Template struct {
	Metadata     TemplateMetadata    `yaml:"metadata"`
	Applications []types.AppConfig   `yaml:"applications"`
	Environment  EnvironmentTemplate `yaml:"environment"`
	System       SystemTemplate      `yaml:"system"`
	Desktop      *DesktopTemplate    `yaml:"desktop,omitempty"`
}

// UnmarshalYAML decodes flat template YAML, translating v2 application entries
// through the same host-aware decoder used by directory templates.
func (t *Template) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			switch value.Content[i].Value {
			case "metadata", "applications", "environment", "system", "desktop":
			default:
				return fmt.Errorf("line %d: field %s not found in type templates.Template", value.Content[i].Line, value.Content[i].Value)
			}
		}
	}
	var raw struct {
		Metadata     TemplateMetadata    `yaml:"metadata"`
		Applications []yaml.Node         `yaml:"applications"`
		Environment  EnvironmentTemplate `yaml:"environment"`
		System       SystemTemplate      `yaml:"system"`
		Desktop      *DesktopTemplate    `yaml:"desktop,omitempty"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	apps, err := decodeTemplateApplicationNodes(raw.Applications)
	if err != nil {
		return err
	}
	t.Metadata = raw.Metadata
	t.Applications = apps
	t.Environment = raw.Environment
	t.System = raw.System
	t.Desktop = raw.Desktop
	return nil
}

// TemplateMetadata contains template information
type TemplateMetadata struct {
	Name          string   `yaml:"name"`
	Version       string   `yaml:"version"`
	Description   string   `yaml:"description"`
	Category      string   `yaml:"category"`
	Tags          []string `yaml:"tags"`
	Author        string   `yaml:"author,omitempty"`
	Homepage      string   `yaml:"homepage,omitempty"`
	Icon          string   `yaml:"icon,omitempty"`
	Screenshots   []string `yaml:"screenshots,omitempty"`
	Platforms     []string `yaml:"platforms"`                // ["linux", "macos", "windows"]
	Difficulty    string   `yaml:"difficulty"`               // "beginner", "intermediate", "advanced"
	EstimatedTime string   `yaml:"estimated_time,omitempty"` // "30 minutes"
	Additive      bool     `yaml:"additive"`                 // true = add to default setup, false = replace setup
}

// EnvironmentTemplate defines environment configuration for templates
type EnvironmentTemplate struct {
	Shell     string            `yaml:"shell"`
	Editor    string            `yaml:"editor"`
	Languages []string          `yaml:"languages"`
	Variables map[string]string `yaml:"variables,omitempty"`
	DotFiles  []string          `yaml:"dotfiles,omitempty"`
	Terminal  TerminalConfig    `yaml:"terminal,omitempty"`
}

// TerminalConfig defines terminal preferences
type TerminalConfig struct {
	Theme       string            `yaml:"theme,omitempty"`
	FontFamily  string            `yaml:"font_family,omitempty"`
	FontSize    int               `yaml:"font_size,omitempty"`
	Colorscheme string            `yaml:"colorscheme,omitempty"`
	Profiles    map[string]string `yaml:"profiles,omitempty"`
}

// SystemTemplate defines system configuration for templates
type SystemTemplate struct {
	GitConfig   bool              `yaml:"configure_git"`
	SSHConfig   bool              `yaml:"configure_ssh"`
	GlobalTheme string            `yaml:"global_theme,omitempty"`
	Services    []string          `yaml:"services,omitempty"`
	Directories []string          `yaml:"directories,omitempty"`
	SystemFiles map[string]string `yaml:"system_files,omitempty"`
}

// DesktopTemplate defines desktop environment configuration
type DesktopTemplate struct {
	Environment string            `yaml:"environment"`
	Themes      []string          `yaml:"themes,omitempty"`
	Extensions  []string          `yaml:"extensions,omitempty"`
	Shortcuts   map[string]string `yaml:"shortcuts,omitempty"`
	Wallpaper   string            `yaml:"wallpaper,omitempty"`
}

// TemplateManager handles template operations
type TemplateManager struct {
	builtinTemplates fs.FS
	userTemplatesDir string
	paths            devexpaths.Dirs
}

// NewTemplateManager creates a new template manager. Built-in templates come
// from the binary itself, so they always match the running DevEx version.
func NewTemplateManager(homeDir string) *TemplateManager {
	return &TemplateManager{
		builtinTemplates: assets.Templates,
		userTemplatesDir: filepath.Join(devexpaths.ForHome(homeDir).Config, "templates"),
		paths:            devexpaths.ForHome(homeDir),
	}
}

// GetAvailableTemplates returns all available templates with user overrides
func (tm *TemplateManager) GetAvailableTemplates() ([]Template, error) {
	templateMap := make(map[string]Template)

	// Load built-in templates first
	builtinTemplates, err := tm.loadTemplatesFromFS(tm.builtinTemplates)
	if err != nil {
		fmt.Printf("Warning: Failed to load built-in templates: %v\n", err)
	} else {
		for _, template := range builtinTemplates {
			templateMap[template.Metadata.Name] = template
		}
	}

	// Load user templates and allow them to override built-in ones
	userTemplates, err := tm.loadTemplatesFromDir(tm.readTemplatesDir())
	if err != nil {
		// User templates directory might not exist, that's okay
		fmt.Printf("Note: No user templates found (%v)\n", err)
	} else {
		for _, template := range userTemplates {
			if _, exists := templateMap[template.Metadata.Name]; exists {
				fmt.Printf("Note: User template '%s' overriding built-in template\n", template.Metadata.Name)
			}
			templateMap[template.Metadata.Name] = template
		}
	}

	// Convert map back to slice
	templates := make([]Template, 0, len(templateMap))
	for _, template := range templateMap {
		templates = append(templates, template)
	}

	return templates, nil
}

// ListTemplatesSources returns templates with their source information
func (tm *TemplateManager) ListTemplatesSources() (map[string]string, error) {
	sources := make(map[string]string)

	// Load built-in templates first
	builtinTemplates, err := tm.loadTemplatesFromFS(tm.builtinTemplates)
	if err == nil {
		for _, template := range builtinTemplates {
			sources[template.Metadata.Name] = "built-in"
		}
	}

	// Load user templates and mark overrides
	userTemplates, err := tm.loadTemplatesFromDir(tm.readTemplatesDir())
	if err == nil {
		for _, template := range userTemplates {
			if _, exists := sources[template.Metadata.Name]; exists {
				sources[template.Metadata.Name] = "user (overriding built-in)"
			} else {
				sources[template.Metadata.Name] = "user"
			}
		}
	}

	return sources, nil
}

// GetTemplate retrieves a specific template by name
func (tm *TemplateManager) GetTemplate(name string) (*Template, error) {
	templates, err := tm.GetAvailableTemplates()
	if err != nil {
		return nil, err
	}

	for _, template := range templates {
		if template.Metadata.Name == name {
			return &template, nil
		}
	}

	return nil, fmt.Errorf("template '%s' not found", name)
}

// SaveTemplate saves a template to the user templates directory
func (tm *TemplateManager) SaveTemplate(template Template) error {
	// Ensure user templates directory exists
	if err := os.MkdirAll(tm.userTemplatesDir, 0750); err != nil {
		return fmt.Errorf("failed to create templates directory: %w", err)
	}

	// Create filename from template name
	filename := fmt.Sprintf("%s.yaml", strings.ToLower(strings.ReplaceAll(template.Metadata.Name, " ", "-")))
	path := filepath.Join(tm.userTemplatesDir, filename)

	// Marshal template to YAML
	data, err := yaml.Marshal(template)
	if err != nil {
		return fmt.Errorf("failed to marshal template: %w", err)
	}

	// Write to file
	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("failed to save template: %w", err)
	}

	return nil
}

// ValidateTemplate validates a template structure
func (tm *TemplateManager) ValidateTemplate(template Template) error {
	// Check required metadata
	if template.Metadata.Name == "" {
		return fmt.Errorf("template name is required")
	}
	if template.Metadata.Description == "" {
		return fmt.Errorf("template description is required")
	}
	if template.Metadata.Category == "" {
		return fmt.Errorf("template category is required")
	}

	// Validate applications
	for _, app := range template.Applications {
		// Name-only entries are catalog references, resolved by the planner.
		if app.Name != "" && app.InstallMethod == "" && app.InstallCommand == "" && len(app.Packages) == 0 {
			continue
		}
		if err := app.Validate(); err != nil {
			return fmt.Errorf("invalid application '%s': %w", app.Name, err)
		}
	}

	// Validate platforms
	validPlatforms := map[string]bool{
		"linux":   true,
		"macos":   true,
		"windows": true,
	}
	for _, platform := range template.Metadata.Platforms {
		if !validPlatforms[platform] {
			return fmt.Errorf("invalid platform '%s'", platform)
		}
	}

	// Validate difficulty
	validDifficulties := map[string]bool{
		"beginner":     true,
		"intermediate": true,
		"advanced":     true,
	}
	if template.Metadata.Difficulty != "" && !validDifficulties[template.Metadata.Difficulty] {
		return fmt.Errorf("invalid difficulty level '%s'", template.Metadata.Difficulty)
	}

	return nil
}

// loadTemplatesFromDir loads templates from a directory
func (tm *TemplateManager) loadTemplatesFromDir(dir string) ([]Template, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return make([]Template, 0), nil // Directory doesn't exist, return empty slice
	}
	return tm.loadTemplatesFromFS(os.DirFS(dir))
}

// loadTemplatesFromFS loads templates from the root of fsys.
func (tm *TemplateManager) loadTemplatesFromFS(fsys fs.FS) ([]Template, error) {
	templates := make([]Template, 0)

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("failed to read templates directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			template, err := tm.loadLegacyTemplateFromDirectory(fsys, entry.Name())
			if err != nil {
				fmt.Printf("Warning: failed to load directory template %s: %v\n", entry.Name(), err)
				continue
			}
			if err := tm.ValidateTemplate(template); err != nil {
				fmt.Printf("Warning: invalid directory template %s: %v\n", entry.Name(), err)
				continue
			}
			templates = append(templates, template)
			continue
		}

		if !strings.HasSuffix(entry.Name(), ".yaml") && !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}

		data, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			fmt.Printf("Warning: failed to read template %s: %v\n", entry.Name(), err)
			continue
		}
		if isCanonicalTemplateData(data) {
			continue
		}

		var template Template
		if err := yaml.Unmarshal(data, &template); err != nil {
			fmt.Printf("Warning: failed to parse template %s: %v\n", entry.Name(), err)
			continue
		}

		// Validate template
		if err := tm.ValidateTemplate(template); err != nil {
			fmt.Printf("Warning: invalid template %s: %v\n", entry.Name(), err)
			continue
		}

		templates = append(templates, template)
	}

	return templates, nil
}

func (tm *TemplateManager) loadLegacyTemplateFromDirectory(fsys fs.FS, dir string) (Template, error) {
	manifestData, err := fs.ReadFile(fsys, path.Join(dir, "manifest.yaml"))
	if err != nil {
		return Template{}, fmt.Errorf("failed to read manifest: %w", err)
	}

	var manifest directoryTemplateManifest
	if err := yaml.Unmarshal(manifestData, &manifest); err != nil {
		return Template{}, fmt.Errorf("failed to parse manifest: %w", err)
	}

	apps, err := loadDirectoryTemplateApplications(fsys, path.Join(dir, "applications.yaml"))
	if err != nil {
		return Template{}, err
	}

	template := Template{
		Metadata: TemplateMetadata{
			Name:        manifest.ID,
			Version:     manifest.Version,
			Description: manifest.Description,
			Category:    firstTemplateCategory(manifest.Categories),
			Tags:        manifest.Tags,
			Author:      manifest.Author,
			Homepage:    manifest.Homepage,
			Platforms:   []string{"linux", "macos", "windows"},
			Difficulty:  "intermediate",
			Additive:    true,
		},
		Applications: apps,
		Environment: EnvironmentTemplate{
			Shell:  "zsh",
			Editor: "vim",
		},
		System: SystemTemplate{
			GitConfig: true,
			SSHConfig: true,
		},
	}
	return template, nil
}

func firstTemplateCategory(categories []string) string {
	if len(categories) == 0 {
		return "development"
	}
	return categories[0]
}

func isCanonicalTemplateData(data []byte) bool {
	var spec TemplateSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return false
	}
	return spec.SchemaVersion == TemplateSchemaVersion
}

func (tm *TemplateManager) readTemplatesDir() string { return tm.paths.ReadPath(tm.userTemplatesDir) }
