package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"gopkg.in/yaml.v3"
)

// PluginSchemaChecker validates configuration sections against the schemas
// their plugins own. It is the subset of pluginschema the validator needs, so
// configuration loading works with no plugin system at all.
type PluginSchemaChecker interface {
	CheckSettings(ctx context.Context, file string, blocks map[string]map[string]any) []pluginschema.Finding
	CheckPluginCommand(ctx context.Context, file, app, field, command string) []pluginschema.Finding
	CheckProviderSection(ctx context.Context, file, app, field, provider string, section map[string]any) []pluginschema.Finding
}

// ValidatePluginSections checks every section a plugin owns: the `plugins:`
// blocks in the user's configuration, the provider section each catalog install
// option carries, and any catalog plugin commands. A section whose plugin
// cannot be asked is reported as unvalidated (for user settings) or skipped
// (for catalog options), never dropped.
func ValidatePluginSections(ctx context.Context, checker PluginSchemaChecker, blocks map[string]map[string]any, dirs []string, apps []types.CrossPlatformApp, sources map[string]string) []Diagnostic {
	if checker == nil {
		return nil
	}
	var diagnostics []Diagnostic
	for _, finding := range checker.CheckSettings(ctx, pluginSettingsFile(dirs), blocks) {
		diagnostics = append(diagnostics, pluginDiagnostic(finding))
	}
	for _, app := range apps {
		if err := ctx.Err(); err != nil {
			return diagnostics
		}
		file := sources[strings.ToLower(app.Name)]
		for i, opt := range app.Install {
			field := fmt.Sprintf("install[%d]", i)
			if opt.Provider == types.InstallMethodPlugin {
				if command := strings.TrimSpace(opt.InstallCommand()); command != "" {
					for _, finding := range checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.packages", command) {
						diagnostics = append(diagnostics, pluginDiagnostic(finding))
					}
				}
				if command := strings.TrimSpace(opt.UninstallCommand()); command != "" {
					for _, finding := range checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.options.uninstall_command", command) {
						diagnostics = append(diagnostics, pluginDiagnostic(finding))
					}
				}
				if command := strings.TrimSpace(opt.UpgradeCommand()); command != "" {
					for _, finding := range checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.options.upgrade_command", command) {
						diagnostics = append(diagnostics, pluginDiagnostic(finding))
					}
				}
				continue
			}
			if len(opt.Config) > 0 && opt.Provider != "" {
				findings := checker.CheckProviderSection(ctx, file, app.Name, field+"."+opt.Provider, opt.Provider, opt.Config)
				if len(findings) > 0 && shippedSection(app.Name, opt) {
					// Nothing the user can fix here: the installed plugin is
					// older than this DevEx. It is updated when it is used.
					continue
				}
				for _, finding := range findings {
					diagnostics = append(diagnostics, pluginDiagnostic(finding))
				}
			}
		}
	}
	return diagnostics
}

// shippedSection reports whether opt carries the provider section this binary
// ships for the application, unchanged.
func shippedSection(name string, opt types.InstallOption) bool {
	apps, err := bundledApplications()
	if err != nil {
		return false
	}
	section, err := json.Marshal(opt.Config)
	if err != nil {
		return false
	}
	for _, app := range apps {
		if !strings.EqualFold(app.Name, name) {
			continue
		}
		for _, shipped := range app.Install {
			if shipped.Provider != opt.Provider {
				continue
			}
			if other, err := json.Marshal(shipped.Config); err == nil && bytes.Equal(section, other) {
				return true
			}
		}
	}
	return false
}

// pluginSettingsFile names the highest-precedence plugins.yaml present, so a
// diagnostic points at the file the block was actually read from.
func pluginSettingsFile(dirs []string) string {
	file := ""
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "plugins.yaml")
		if info, err := configoverlay.Stat(candidate); err == nil && !info.IsDir() {
			file = candidate
		}
	}
	return file
}

// pluginDiagnostic names the application whose install option carried the
// section, so the finding reads file, app, then pointer.
func pluginDiagnostic(finding pluginschema.Finding) Diagnostic {
	field := finding.Field
	if finding.App != "" {
		field = finding.App + " " + field
	}
	diagnostic := Diagnostic{
		Severity: SeverityError,
		Category: CategoryPluginSchema,
		File:     finding.File,
		Field:    field,
		Message:  finding.Message,
	}
	if finding.Unvalidated {
		diagnostic.Severity = SeverityWarning
		diagnostic.Category = CategoryPluginUnvalidated
	}
	return diagnostic
}

// applicationSourceFiles maps each application's name to the file it was read
// from, so a finding in a catalog plugin command names that file the way
// `config validate` does. Only the name of each definition is decoded.
func applicationSourceFiles(dirs []string) map[string]string {
	groups := []struct {
		name  string
		depth int
	}{
		{"applications", 4},
		{"environments/programming-languages", 1},
		{"environments/shell", 1},
	}
	sources := map[string]string{}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		// A still-supported monolithic applications.yaml names every
		// application it holds.
		for name := range legacyApplicationNames(filepath.Join(dir, "applications.yaml")) {
			sources[name] = filepath.Join(dir, "applications.yaml")
		}
		for _, group := range groups {
			root := filepath.Join(dir, group.name)
			files, err := configFilesIfPresent(root, group.depth)
			if err != nil {
				continue
			}
			for _, name := range files {
				path := filepath.Join(root, name)
				data, err := configoverlay.ReadFile(path)
				if err != nil {
					continue
				}
				var definition struct {
					Name string `yaml:"name"`
				}
				if err := yaml.Unmarshal(data, &definition); err != nil {
					continue
				}
				if definition.Name = strings.TrimSpace(definition.Name); definition.Name != "" {
					sources[strings.ToLower(definition.Name)] = path
				}
			}
		}
	}
	return sources
}

// legacyApplicationNames reads the application names a monolithic
// applications.yaml declares, lowercased. The file nests its definitions
// under `applications` or under category keys, so every sequence entry with a
// name counts, as the schema validator reads them.
func legacyApplicationNames(path string) map[string]bool {
	data, err := configoverlay.ReadFile(path)
	if err != nil {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil
	}
	names := map[string]bool{}
	collectDefinitionNames(&root, names, 0)
	return names
}

// collectDefinitionNames records the `name` of every mapping inside a
// sequence, however the file groups them.
func collectDefinitionNames(node *yaml.Node, names map[string]bool, depth int) {
	if node == nil || depth > 8 {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			if child.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(child.Content); i += 2 {
					if child.Content[i].Value != "name" {
						continue
					}
					if name := strings.TrimSpace(child.Content[i+1].Value); name != "" {
						names[strings.ToLower(name)] = true
					}
				}
			}
			collectDefinitionNames(child, names, depth+1)
		}
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			collectDefinitionNames(node.Content[i], names, depth+1)
		}
	}
}

// RequirePluginConfig stops a command before it plans anything when a
// plugin-owned section is invalid. Unvalidated sections do not stop it: a
// plugin that is not installed yet, or an offline run, still installs.
func RequirePluginConfig(ctx context.Context, checker PluginSchemaChecker, settings CrossPlatformSettings) error {
	if checker == nil {
		return nil
	}
	dirs := EffectiveConfigDirs(settings)
	diagnostics := ValidatePluginSections(ctx, checker, settings.Plugins, dirs, settings.GetAllApps(), applicationSourceFiles(dirs))
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity != SeverityError {
			continue
		}
		where := diagnostic.Field
		if diagnostic.File != "" {
			where = diagnostic.File + ": " + where
		}
		return fmt.Errorf("plugin configuration is invalid: %s: %s", where, diagnostic.Message)
	}
	return nil
}
