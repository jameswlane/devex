package templates

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const TemplateSchemaVersion = "devex.template/v1"

type LifecycleAction string

const (
	LifecycleInstall  LifecycleAction = "install"
	LifecycleMaintain LifecycleAction = "maintain"
	LifecycleStatus   LifecycleAction = "status"
	LifecycleRemove   LifecycleAction = "remove"
)

type TemplateSpec struct {
	appFindings   `yaml:"-" json:"-"`
	SchemaVersion string                                 `yaml:"schema_version"`
	ID            string                                 `yaml:"id"`
	Name          string                                 `yaml:"name"`
	Version       string                                 `yaml:"version"`
	Description   string                                 `yaml:"description"`
	Author        string                                 `yaml:"author,omitempty"`
	Homepage      string                                 `yaml:"homepage,omitempty"`
	License       string                                 `yaml:"license,omitempty"`
	Tags          []string                               `yaml:"tags,omitempty"`
	Categories    []string                               `yaml:"categories,omitempty"`
	Inputs        map[string]TemplateInput               `yaml:"inputs,omitempty"`
	Lifecycle     map[LifecycleAction][]TemplateStepSpec `yaml:"lifecycle"`
	Metadata      map[string]any                         `yaml:"metadata,omitempty"`
}

type TemplateSpecWithSource struct {
	Spec   TemplateSpec
	Source string
}

type TemplateInput struct {
	Type        string                   `yaml:"type"`
	Prompt      string                   `yaml:"prompt"`
	Required    bool                     `yaml:"required,omitempty"`
	Sensitive   bool                     `yaml:"sensitive,omitempty"`
	Default     any                      `yaml:"default,omitempty"`
	Options     []TemplateInputOption    `yaml:"options,omitempty"`
	Validation  *TemplateInputValidation `yaml:"validation,omitempty"`
	Description string                   `yaml:"description,omitempty"`
}

type TemplateInputOption struct {
	Label       string `yaml:"label"`
	Value       string `yaml:"value"`
	Description string `yaml:"description,omitempty"`
	Default     bool   `yaml:"default,omitempty"`
}

type TemplateInputValidation struct {
	Pattern string `yaml:"pattern,omitempty"`
	Message string `yaml:"message,omitempty"`
	Min     *int   `yaml:"min,omitempty"`
	Max     *int   `yaml:"max,omitempty"`
}

type TemplateStepSpec struct {
	Idempotent  bool                   `yaml:"idempotent,omitempty"`
	ID          string                 `yaml:"id"`
	Order       int                    `yaml:"order,omitempty"`
	If          string                 `yaml:"if,omitempty"`
	App         *TemplateAppAction     `yaml:"app,omitempty"`
	Plugin      *TemplatePluginAction  `yaml:"plugin,omitempty"`
	Shell       *TemplateShellAction   `yaml:"shell,omitempty"`
	File        *TemplateFileAction    `yaml:"file,omitempty"`
	Service     *TemplateServiceAction `yaml:"service,omitempty"`
	Group       *TemplateGroupAction   `yaml:"group,omitempty"`
	Resources   []TemplateResource     `yaml:"resources,omitempty"`
	OnError     string                 `yaml:"on_error,omitempty"`
	DependsOn   []string               `yaml:"depends_on,omitempty"`
	Description string                 `yaml:"description,omitempty"`
}

type TemplateAppAction struct {
	legacy    bool             // Converted applications contain literal text.
	Ref       string           `yaml:"ref,omitempty"`
	Optional  bool             `yaml:"optional,omitempty"`
	Name      string           `yaml:"name,omitempty"`
	Category  string           `yaml:"category,omitempty"`
	Installer string           `yaml:"installer,omitempty"`
	Command   string           `yaml:"command,omitempty"`
	Args      []string         `yaml:"args,omitempty"`
	App       *types.AppConfig `yaml:"definition,omitempty"`
	Metadata  map[string]any   `yaml:"metadata,omitempty"`
	// CatalogArgs marks args copied from the app's own install entry, not
	// written in the template. See PlannedStep.CatalogArgs.
	CatalogArgs bool `yaml:"-"`
}

type TemplatePluginAction struct {
	Name       string            `yaml:"name"`
	Command    string            `yaml:"command"`
	Args       []string          `yaml:"args,omitempty"`
	Env        map[string]string `yaml:"env,omitempty"`
	WorkingDir string            `yaml:"working_dir,omitempty"`
	Metadata   map[string]any    `yaml:"metadata,omitempty"`
	// MinVersion is the oldest plugin release that supports this step. DevEx
	// updates an older installed plugin before running the step.
	MinVersion string `yaml:"min_version,omitempty"`
}

type TemplateShellAction struct {
	Command    string            `yaml:"command"`
	Args       []string          `yaml:"args,omitempty"`
	Env        map[string]string `yaml:"env,omitempty"`
	WorkingDir string            `yaml:"working_dir,omitempty"`
}

type TemplateFileAction struct {
	Operation   string `yaml:"operation"`
	Source      string `yaml:"source,omitempty"`
	Destination string `yaml:"destination,omitempty"`
	Content     string `yaml:"content,omitempty"`
}

type TemplateServiceAction struct {
	Name   string `yaml:"name"`
	Action string `yaml:"action"`
}

type TemplateGroupAction struct {
	Name string `yaml:"name,omitempty"`
}

type TemplateResource struct {
	Type       string         `yaml:"type"`
	Name       string         `yaml:"name"`
	ExternalID string         `yaml:"external_id,omitempty"`
	Metadata   map[string]any `yaml:"metadata,omitempty"`
}

type directoryTemplateManifest struct {
	ID          string         `yaml:"id"`
	Name        string         `yaml:"name"`
	Version     string         `yaml:"version"`
	Description string         `yaml:"description"`
	Author      string         `yaml:"author,omitempty"`
	Homepage    string         `yaml:"homepage,omitempty"`
	License     string         `yaml:"license,omitempty"`
	Categories  []string       `yaml:"categories,omitempty"`
	Tags        []string       `yaml:"tags,omitempty"`
	Files       []string       `yaml:"files,omitempty"`
	Metadata    map[string]any `yaml:"metadata,omitempty"`
}

func (tm *TemplateManager) GetAvailableTemplateSpecs() ([]TemplateSpec, error) {
	specsWithSources, err := tm.GetAvailableTemplateSpecsWithSources()
	if err != nil {
		return nil, err
	}
	specs := make([]TemplateSpec, 0, len(specsWithSources))
	for _, item := range specsWithSources {
		specs = append(specs, item.Spec)
	}
	return specs, nil
}

func (tm *TemplateManager) GetAvailableTemplateSpecsWithSources() ([]TemplateSpecWithSource, error) {
	specMap := make(map[string]TemplateSpec)
	sourceMap := make(map[string]string)

	builtinSpecs, _, err := tm.loadTemplateSpecsFromFS(tm.builtinTemplates)
	if err != nil {
		log.Warn("Failed to load built-in template specs", "error", err)
	} else {
		for _, spec := range builtinSpecs {
			specMap[spec.ID] = spec
			sourceMap[spec.ID] = "builtin"
		}
	}

	userSpecs, _, err := tm.loadTemplateSpecsFromDir(tm.userTemplatesDir)
	if err != nil {
		log.Info("No user template specs found", "error", err)
	} else {
		for _, spec := range userSpecs {
			// GetTemplateSpec uses the first one that declares the ID.
			if sourceMap[spec.ID] == "user" {
				continue
			}
			specMap[spec.ID] = spec
			sourceMap[spec.ID] = "user"
		}
	}

	specs := make([]TemplateSpecWithSource, 0, len(specMap))
	for _, spec := range specMap {
		specs = append(specs, TemplateSpecWithSource{
			Spec:   spec,
			Source: sourceMap[spec.ID],
		})
	}
	return specs, nil
}

func (tm *TemplateManager) GetTemplateSpec(id string) (*TemplateSpec, error) {
	userSpec, err := tm.GetUserTemplateSpec(id)
	if err != nil || userSpec != nil {
		return userSpec, err
	}

	builtinSpecs, _, err := tm.loadTemplateSpecsFromFS(tm.builtinTemplates)
	if err != nil {
		return nil, err
	}
	for _, spec := range builtinSpecs {
		if spec.ID == id {
			return &spec, nil
		}
	}
	return nil, fmt.Errorf("template spec '%s' not found", id)
}

// GetUserTemplateSpec returns the user's own template with this ID, or nil when
// they have none. It fails when theirs doesn't load, so that a caller doesn't
// fall back to a built-in template that the user meant to replace.
func (tm *TemplateManager) GetUserTemplateSpec(id string) (*TemplateSpec, error) {
	specs, loadErrors, err := tm.loadTemplateSpecsFromDir(tm.userTemplatesDir)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if spec.ID == id {
			return &spec, nil
		}
	}
	if loadErr := loadErrors[id]; loadErr != nil {
		return nil, fmt.Errorf("failed to load user template %q: %w", id, loadErr)
	}
	return nil, nil
}

func (tm *TemplateManager) ValidateTemplateSpec(spec TemplateSpec) error {
	return validateTemplateSpec(spec, defaultSystemFacts())
}

func validateTemplateSpec(spec TemplateSpec, system map[string]string) error {
	if spec.SchemaVersion != TemplateSchemaVersion {
		return fmt.Errorf("unsupported template schema version '%s'", spec.SchemaVersion)
	}
	if spec.ID == "" {
		return fmt.Errorf("template id is required")
	}
	if err := validateTemplateID(spec.ID); err != nil {
		return err
	}
	if spec.Name == "" {
		return fmt.Errorf("template name is required")
	}
	if spec.Version == "" {
		return fmt.Errorf("template version is required")
	}
	if len(spec.Lifecycle) == 0 {
		return fmt.Errorf("template lifecycle is required")
	}

	validActions := map[LifecycleAction]bool{
		LifecycleInstall:  true,
		LifecycleMaintain: true,
		LifecycleStatus:   true,
		LifecycleRemove:   true,
	}
	for _, action := range slices.Sorted(maps.Keys(spec.Lifecycle)) {
		steps := spec.Lifecycle[action]
		if !validActions[action] {
			return fmt.Errorf("invalid lifecycle action '%s'", action)
		}
		seenSteps := make(map[string]bool)
		for _, step := range steps {
			if err := checkStepExpressions(step, spec.Inputs, system); err != nil {
				return fmt.Errorf("invalid %s step %q: %w", action, step.ID, err)
			}
			if err := validateTemplateStep(step, seenSteps); err != nil {
				return fmt.Errorf("invalid %s step '%s': %w", action, step.ID, err)
			}
		}
		if err := validateDependsOnReferences(steps); err != nil {
			return fmt.Errorf("invalid %s lifecycle dependencies: %w", action, err)
		}
	}

	for _, key := range slices.Sorted(maps.Keys(spec.Inputs)) {
		input := spec.Inputs[key]
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("input key is required")
		}
		if input.Type == "" {
			return fmt.Errorf("input '%s' type is required", key)
		}
		if !isValidTemplateInputType(input.Type) {
			return fmt.Errorf("input '%s' has invalid type '%s'", key, input.Type)
		}
	}

	return nil
}

func validateTemplateStep(step TemplateStepSpec, seen map[string]bool) error {
	if step.ID == "" {
		return fmt.Errorf("step id is required")
	}
	if err := validateStepID(step.ID); err != nil {
		return err
	}
	if seen[step.ID] {
		return fmt.Errorf("duplicate step id")
	}
	seen[step.ID] = true
	if err := validateOnError(step.OnError); err != nil {
		return err
	}
	if err := validateResourceDeclarations(step.Resources); err != nil {
		return err
	}

	actions := 0
	if step.App != nil {
		actions++
		if step.App.Ref == "" && step.App.Name == "" && step.App.App == nil {
			return fmt.Errorf("app step requires ref, name, or definition")
		}
		if step.App.Optional && strings.TrimSpace(step.App.Ref) == "" {
			return fmt.Errorf("app optional requires ref")
		}
		if err := validateAppDefinition(step.App.App); err != nil {
			return err
		}
		if step.App.Installer != "" {
			if err := validatePluginName(step.App.Installer); err != nil {
				return fmt.Errorf("invalid app installer: %w", err)
			}
		}
		if step.App.Command != "" {
			if err := validateLifecycleCommand(step.App.Command); err != nil {
				return fmt.Errorf("invalid app command: %w", err)
			}
		}
		if err := validateDockerLikeArgs(step.App.Args); err != nil {
			return err
		}
	}
	if step.Plugin != nil {
		actions++
		if step.Plugin.Name == "" {
			return fmt.Errorf("plugin name is required")
		}
		if err := validatePluginName(step.Plugin.Name); err != nil {
			return err
		}
		if step.Plugin.Command == "" {
			return fmt.Errorf("plugin command is required")
		}
		if err := validateLifecycleCommand(step.Plugin.Command); err != nil {
			return err
		}
		if err := validateEnvironment(step.Plugin.Env); err != nil {
			return err
		}
		if err := validatePathValue("plugin working_dir", step.Plugin.WorkingDir, false); err != nil {
			return err
		}
		if err := validateDockerLikeArgs(step.Plugin.Args); err != nil {
			return err
		}
		if step.Plugin.MinVersion != "" {
			if _, err := semver.StrictNewVersion(strings.TrimPrefix(step.Plugin.MinVersion, "v")); err != nil {
				return fmt.Errorf("plugin min_version %q must be a semantic version such as 1.2.3: %w", step.Plugin.MinVersion, err)
			}
		}
	}
	if step.Shell != nil {
		actions++
		if step.Shell.Command == "" {
			return fmt.Errorf("shell command is required")
		}
		if err := validateShellCommandBase(step.Shell.Command); err != nil {
			return err
		}
		if err := validateEnvironment(step.Shell.Env); err != nil {
			return err
		}
		if err := validatePathValue("shell working_dir", step.Shell.WorkingDir, false); err != nil {
			return err
		}
	}
	if step.File != nil {
		actions++
		if step.File.Operation == "" {
			return fmt.Errorf("file operation is required")
		}
		if err := validateLifecycleCommand(step.File.Operation); err != nil {
			return err
		}
		if err := validatePathValue("file source", step.File.Source, false); err != nil {
			return err
		}
		if err := validatePathValue("file destination", step.File.Destination, step.File.Operation != "remove"); err != nil {
			return err
		}
	}
	if step.Service != nil {
		actions++
		if step.Service.Name == "" || step.Service.Action == "" {
			return fmt.Errorf("service name and action are required")
		}
		if !isTemplated(step.Service.Name) {
			if err := validateServiceName(step.Service.Name); err != nil {
				return err
			}
		}
		if err := validateLifecycleCommand(step.Service.Action); err != nil {
			return err
		}
	}
	if step.Group != nil {
		actions++
	}
	if actions != 1 {
		return fmt.Errorf("step must define exactly one primary action")
	}
	return nil
}

func validateDependsOnReferences(steps []TemplateStepSpec) error {
	ids := make(map[string]bool, len(steps))
	for _, step := range steps {
		ids[step.ID] = true
	}
	for _, step := range steps {
		for _, dep := range step.DependsOn {
			if dep == "" {
				return fmt.Errorf("step '%s' has empty depends_on reference", step.ID)
			}
			if !ids[dep] {
				return fmt.Errorf("step '%s' depends on unknown step '%s'", step.ID, dep)
			}
		}
	}
	return nil
}

func (tm *TemplateManager) loadTemplateSpecsFromDir(dir string) ([]TemplateSpec, map[string]error, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return make([]TemplateSpec, 0), nil, nil
	}
	return tm.loadTemplateSpecsFromFS(os.DirFS(dir))
}

// loadTemplateSpecsFromFS loads every valid template spec at the root of fsys.
// The map holds the error for each template that didn't load, by template ID.
func (tm *TemplateManager) loadTemplateSpecsFromFS(fsys fs.FS) ([]TemplateSpec, map[string]error, error) {
	specs := make([]TemplateSpec, 0)
	loadErrors := make(map[string]error)

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read templates directory: %w", err)
	}

	for _, entry := range entries {
		name := entry.Name()
		var (
			spec    TemplateSpec
			loadErr error
			loaded  bool
		)

		switch {
		case entry.IsDir():
			spec, loadErr = tm.loadDirectoryTemplateSpec(fsys, name)
			loaded = loadErr == nil
		case strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml"):
			spec, loadErr = tm.loadFlatTemplateSpecFS(fsys, name)
			loaded = loadErr == nil
		default:
			continue
		}

		if loadErr != nil {
			log.Warn("Failed to load template spec", "template", entry.Name(), "error", loadErr)
			loadErrors[brokenTemplateID(fsys, entry)] = loadErr
			continue
		}
		if !loaded {
			continue
		}
		if err := tm.ValidateTemplateSpec(spec); err != nil {
			log.Warn("Invalid template spec", "template", entry.Name(), "error", err)
			loadErrors[brokenTemplateID(fsys, entry)] = err
			continue
		}
		specs = append(specs, spec)
	}

	return specs, loadErrors, nil
}

// brokenTemplateID returns the ID that a template which doesn't load declares,
// or its file or directory name when the YAML can't be read.
func brokenTemplateID(fsys fs.FS, entry fs.DirEntry) string {
	name := entry.Name()
	file := name
	if entry.IsDir() {
		file = path.Join(name, "manifest.yaml")
	}
	// Read the YAML tree, which keeps the keys that decode when others don't.
	var doc yaml.Node
	if data, err := fs.ReadFile(fsys, file); err == nil && yaml.Unmarshal(data, &doc) == nil && len(doc.Content) > 0 {
		if id := yamlMapValue(doc.Content[0], "id"); id != nil && id.Value != "" {
			return id.Value
		}
		if metadata := yamlMapValue(doc.Content[0], "metadata"); metadata != nil {
			if title := yamlMapValue(metadata, "name"); title != nil && title.Value != "" {
				return slugifyTemplateID(title.Value)
			}
		}
	}
	return strings.TrimSuffix(name, path.Ext(name))
}

// yamlMapValue returns the value of key in a YAML mapping, or nil.
func yamlMapValue(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// templateSchemaVersion returns the schema_version of a template file, or "" for
// the older format.
func templateSchemaVersion(data []byte) (string, error) {
	var header struct {
		SchemaVersion string `yaml:"schema_version"`
	}
	err := yaml.Unmarshal(data, &header)
	return header.SchemaVersion, err
}

// decodeStrictTemplateSpec rejects keys that TemplateSpec doesn't have.
func decodeStrictTemplateSpec(data []byte) (TemplateSpec, error) {
	var spec TemplateSpec
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to parse template spec: %w", err)
	}
	return spec, nil
}

func (tm *TemplateManager) loadFlatTemplateSpec(filePath string) (TemplateSpec, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to read template: %w", err)
	}
	return tm.parseFlatTemplateSpec(data)
}

func (tm *TemplateManager) loadFlatTemplateSpecFS(fsys fs.FS, name string) (TemplateSpec, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to read template: %w", err)
	}
	return tm.parseFlatTemplateSpec(data)
}

func (tm *TemplateManager) parseFlatTemplateSpec(data []byte) (TemplateSpec, error) {
	version, err := templateSchemaVersion(data)
	if err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to parse template spec: %w", err)
	}
	if version == TemplateSchemaVersion {
		return decodeStrictTemplateSpec(data)
	}

	var legacy Template
	if err := yaml.Unmarshal(data, &legacy); err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to parse legacy template: %w", err)
	}
	if err := tm.ValidateTemplate(legacy); err != nil {
		return TemplateSpec{}, err
	}
	return ConvertLegacyTemplateToSpec(legacy)
}

func (tm *TemplateManager) loadDirectoryTemplateSpec(fsys fs.FS, dir string) (TemplateSpec, error) {
	data, err := fs.ReadFile(fsys, path.Join(dir, "manifest.yaml"))
	if err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to read manifest: %w", err)
	}

	version, err := templateSchemaVersion(data)
	if err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to parse template spec: %w", err)
	}
	if version == TemplateSchemaVersion {
		return decodeStrictTemplateSpec(data)
	}

	return tm.convertDirectoryTemplateToSpec(fsys, dir, data)
}

func ConvertLegacyTemplateToSpec(template Template) (TemplateSpec, error) {
	steps, err := legacyAppsToSteps(template.Applications)
	if err != nil {
		return TemplateSpec{}, err
	}
	spec := TemplateSpec{
		SchemaVersion: TemplateSchemaVersion,
		ID:            slugifyTemplateID(template.Metadata.Name),
		appFindings:   template.appFindings,
		Name:          template.Metadata.Name,
		Version:       template.Metadata.Version,
		Description:   template.Metadata.Description,
		Author:        template.Metadata.Author,
		Homepage:      template.Metadata.Homepage,
		Tags:          template.Metadata.Tags,
		Lifecycle: map[LifecycleAction][]TemplateStepSpec{
			LifecycleInstall: steps,
		},
		Metadata: map[string]any{
			"difficulty":     template.Metadata.Difficulty,
			"estimated_time": template.Metadata.EstimatedTime,
			"platforms":      template.Metadata.Platforms,
			"additive":       template.Metadata.Additive,
			"icon":           template.Metadata.Icon,
		},
	}
	if spec.Version == "" {
		spec.Version = "0.0.0"
	}
	if category := strings.TrimSpace(template.Metadata.Category); category != "" {
		spec.Categories = []string{category}
	}
	return spec, nil
}

func (tm *TemplateManager) convertDirectoryTemplateToSpec(fsys fs.FS, dir string, manifestData []byte) (TemplateSpec, error) {
	var manifest directoryTemplateManifest
	if err := yaml.Unmarshal(manifestData, &manifest); err != nil {
		return TemplateSpec{}, fmt.Errorf("failed to parse manifest: %w", err)
	}

	var diagnostics appFindings
	apps, err := loadDirectoryTemplateApplications(fsys, path.Join(dir, "applications.yaml"), &diagnostics)
	if err != nil {
		return TemplateSpec{}, err
	}
	steps, err := legacyAppsToSteps(apps)
	if err != nil {
		return TemplateSpec{}, err
	}

	spec := TemplateSpec{
		SchemaVersion: TemplateSchemaVersion,
		ID:            manifest.ID,
		appFindings:   diagnostics,
		Name:          manifest.Name,
		Version:       manifest.Version,
		Description:   manifest.Description,
		Author:        manifest.Author,
		Homepage:      manifest.Homepage,
		License:       manifest.License,
		Tags:          manifest.Tags,
		Categories:    manifest.Categories,
		Lifecycle: map[LifecycleAction][]TemplateStepSpec{
			LifecycleInstall: steps,
		},
		Metadata: manifest.Metadata,
	}
	return spec, nil
}

func loadDirectoryTemplateApplications(fsys fs.FS, name string, diagnostics *appFindings) ([]types.AppConfig, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("failed to read applications file: %w", err)
	}

	var raw struct {
		Applications []yaml.Node `yaml:"applications"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse applications file: %w", err)
	}
	return decodeTemplateApplicationNodes(raw.Applications, diagnostics)
}

// Legacy applications are filtered before the planner sees the steps.
// Keep all warnings for validation and only the omitted apps for the plan.
type appFindings struct {
	Diagnostics []config.Diagnostic
	skipped     []SkippedStep
}

// SkippedApps lists the applications left out for a platform DevEx doesn't know.
func (d appFindings) SkippedApps() []SkippedStep { return d.skipped }

func (d *appFindings) record(app types.CrossPlatformApp, index int, skipped bool) {
	warnings := config.PlatformWarnings(app)
	for _, warning := range warnings {
		warning.Field = fmt.Sprintf("applications[%d].%s", index, warning.Field)
		d.Diagnostics = append(d.Diagnostics, warning)
	}
	if !skipped {
		return
	}
	if len(warnings) > 0 {
		var reasons []string
		for _, warning := range warnings {
			reasons = append(reasons, warning.Field+": "+strings.TrimPrefix(warning.Message, app.Name+": "))
		}
		d.skipped = append(d.skipped, SkippedStep{ID: slugifyTemplateID(app.Name), Reason: strings.Join(reasons, ", ")})
		return
	}
	if supported := supportedTemplateAppPlatforms(app); len(supported) > 0 {
		log.Info(fmt.Sprintf("Skipped %s: not supported on %s (supported platforms: %s)", app.Name, types.CatalogOS(), strings.Join(supported, ", ")))
	} else {
		log.Info(fmt.Sprintf("Skipped %s: not supported on %s", app.Name, types.CatalogOS()))
	}
}

func decodeTemplateApplicationNodes(nodes []yaml.Node, diagnostics *appFindings) ([]types.AppConfig, error) {
	appType := reflect.TypeOf(types.CrossPlatformApp{})
	apps := make([]types.AppConfig, 0, len(nodes))
	for i := range nodes {
		if schemaErrs := config.CheckStrictYAMLSchema(&nodes[i], appType); len(schemaErrs) > 0 {
			problem := schemaErrs[0]
			hint := ""
			if problem.Field == "install_method" || problem.Field == "install_command" {
				hint = "; use an install list instead, such as install: [{provider: apt, apt: {packages: [git]}}]"
			}
			return nil, fmt.Errorf("applications[%d].%s: %s%s", i, problem.Field, problem.Message, hint)
		}

		var cross types.CrossPlatformApp
		if err := nodes[i].Decode(&cross); err != nil {
			return nil, fmt.Errorf("failed to parse applications file entry %d: %w", i, err)
		}
		if len(cross.Install) == 0 {
			if err := validateCatalogReferenceNode(&nodes[i], i); err != nil {
				return nil, err
			}
			// Catalog reference entry (for example `- name: docker`).
			apps = append(apps, types.AppConfig{
				BaseConfig: types.BaseConfig{
					Name:        cross.Name,
					Description: cross.Description,
					Category:    cross.Category,
				},
				Default: cross.Default,
			})
			continue
		}
		// Convert the host-matching install option to AppConfig for template steps;
		// skip entries whose install list has no option matching the current host.
		opt := cross.SelectedOption()
		diagnostics.record(cross, i, opt.Provider == "")
		if opt.Provider == "" {
			continue
		}
		apps = append(apps, cross.ToLegacyAppConfig())
	}
	return apps, nil
}

// validateCatalogReferenceNode ensures an application entry without an install
// list only sets keys that a catalog reference preserves (name, description,
// category, default) rather than silently dropping fields such as hooks or
// depends_on.
func validateCatalogReferenceNode(node *yaml.Node, index int) error {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	entries, err := types.FlattenMappingNode(node)
	if err != nil {
		return fmt.Errorf("applications[%d]: %w", index, err)
	}
	for i := 0; i < len(entries); i += 2 {
		switch key := entries[i]; key.Value {
		case "name", "description", "category", "default", "install":
		default:
			return fmt.Errorf("applications[%d].%s: an entry without an install list uses the catalog's definition, which this key can't change (line %d); add an install list to define the application here", index, key.Value, key.Line)
		}
	}
	return nil
}

func supportedTemplateAppPlatforms(app types.CrossPlatformApp) []string {
	var linux, macos, windows bool
	for _, opt := range app.Install {
		if opt.Provider == "" {
			continue
		}
		if len(opt.Platforms) == 0 {
			return []string{"Linux", "macOS", "Windows"}
		}
		if opt.AppliesToOS("linux") {
			linux = true
		}
		if opt.AppliesToOS("darwin") {
			macos = true
		}
		if opt.AppliesToOS("windows") {
			windows = true
		}
	}
	var platforms []string
	if linux {
		platforms = append(platforms, "Linux")
	}
	if macos {
		platforms = append(platforms, "macOS")
	}
	if windows {
		platforms = append(platforms, "Windows")
	}
	return platforms
}

func unusedEnsureStepID(apps []types.AppConfig, provider string) string {
	base := "ensure-" + slugifyTemplateID(provider)
	used := make(map[string]struct{}, len(apps))
	for _, app := range apps {
		used[slugifyTemplateID(app.Name)] = struct{}{}
	}
	if _, exists := used[base]; !exists {
		return base
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d", base, n)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

func legacyAppsToSteps(apps []types.AppConfig) ([]TemplateStepSpec, error) {
	steps := make([]TemplateStepSpec, 0, len(apps)+1)
	ensured := map[string]string{}
	for i, app := range apps {
		appCopy := app
		if app.InstallMethod == "" && app.InstallCommand == "" && len(app.Packages) == 0 {
			steps = append(steps, TemplateStepSpec{
				ID: slugifyTemplateID(app.Name), Order: (i + 1) * 10,
				App: &TemplateAppAction{Ref: app.Name, legacy: true},
			})
			continue
		}
		var dependsOn []string
		if providers.Policy(app.InstallMethod).EnsureTool {
			toolStepID := ensured[app.InstallMethod]
			// The provider needs its tool on the machine, and
			// legacy templates have no way to declare a plugin step themselves.
			if toolStepID == "" {
				toolStepID = unusedEnsureStepID(apps, app.InstallMethod)
				ensured[app.InstallMethod] = toolStepID
				steps = append(steps, TemplateStepSpec{
					ID:          toolStepID,
					Order:       (i+1)*10 - 5,
					Description: "Install " + app.InstallMethod + ", which installs the tools that follow",
					Plugin:      &TemplatePluginAction{Name: providers.PluginPrefix + app.InstallMethod, Command: "ensure-installed"},
				})
			}
			dependsOn = []string{toolStepID}
		}
		args, err := appInstallArgs(&app)
		if err != nil {
			return nil, err
		}
		steps = append(steps, TemplateStepSpec{
			ID:        slugifyTemplateID(app.Name),
			Order:     (i + 1) * 10,
			DependsOn: dependsOn,
			App: &TemplateAppAction{
				Name:      app.Name,
				Category:  app.Category,
				Installer: app.InstallMethod,
				Command:   "install",
				Args:      args,
				App:       &appCopy,
				legacy:    true,
				// `docker run <image>` has to lose its command words before the
				// provider sees it, as it does for a catalog ref.
				CatalogArgs: providers.Policy(app.InstallMethod).Verb != "",
			},
		})
	}
	return steps, nil
}

func validateAppDefinition(app *types.AppConfig) error {
	if app == nil {
		return nil
	}
	if interpolationPattern.MatchString(app.InstallCommand) {
		// Check the surrounding syntax without assuming what an expression supplies.
		command := interpolationPattern.ReplaceAllString(app.InstallCommand, "value")
		if _, err := types.SplitInstallCommand(app.InstallMethod, command); err != nil {
			return fmt.Errorf("install command of %s: %w", app.Name, err)
		}
		return nil
	}
	_, err := appInstallArgs(app)
	return err
}

func appInstallArgs(app *types.AppConfig) ([]string, error) {
	if app.InstallMethod == types.InstallMethodPlugin {
		if err := types.CheckInstallCommandSyntax(app.InstallMethod, app.InstallCommand); err != nil {
			return nil, fmt.Errorf("install command of %s: %w", app.Name, err)
		}
	}
	if app.InstallCommand == "" {
		return append(append([]string(nil), app.Options...), app.Packages...), nil
	}
	args, err := types.SplitInstallCommand(app.InstallMethod, app.InstallCommand)
	if err != nil {
		return nil, fmt.Errorf("install command of %s: %w", app.Name, err)
	}
	return args, nil
}

func slugifyTemplateID(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer(" ", "-", "_", "-", "/", "-", ".", "-")
	return replacer.Replace(value)
}

func isValidTemplateInputType(inputType string) bool {
	switch inputType {
	case "text", "select", "multiselect", "bool":
		return true
	default:
		return false
	}
}

// LoadTemplateSpecFile loads a single flat template or directory manifest via
// the runtime loaders, without the discovery API's skip-on-error behavior.
func (tm *TemplateManager) LoadTemplateSpecFile(path string) (*TemplateSpec, error) {
	var spec TemplateSpec
	var err error
	if filepath.Base(path) == "manifest.yaml" {
		spec, err = tm.loadDirectoryTemplateSpec(os.DirFS(filepath.Dir(path)), ".")
	} else {
		spec, err = tm.loadFlatTemplateSpec(path)
	}
	if err != nil {
		return nil, err
	}
	return &spec, nil
}
