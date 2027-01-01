package config

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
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

// allUnvalidatedReporter is an optional interface for checkers that never run
// plugins (such as the read-only MCP server). When it returns true, every
// user-written plugin section is reported and promoted under strict validation,
// regardless of target platform or whether a plugins: block sets provider
// fields.
type allUnvalidatedReporter interface {
	ReportAllUnvalidated() bool
}

func reportAllUnvalidated(checker PluginSchemaChecker) bool {
	reporter, ok := checker.(allUnvalidatedReporter)
	return ok && reporter.ReportAllUnvalidated()
}

// ValidatePluginSections checks every section a plugin owns: the `plugins:`
// blocks in the user's configuration, the provider section each catalog install
// option carries, and any catalog plugin commands. A section whose plugin
// cannot be asked is reported as unvalidated, never dropped: as a warning, or
// with strict as an error. An install option's section is reported only when
// the user defined it and its provider runs on this platform, because on a
// fresh machine no shipped one can be checked. catalogApps are the known
// applications this binary may not ship.
func ValidatePluginSections(ctx context.Context, checker PluginSchemaChecker, blocks map[string]map[string]any, dirs []string, apps, catalogApps []types.CrossPlatformApp, sources map[string]string, strict bool) []Diagnostic {
	if checker == nil {
		return nil
	}
	reportAll := reportAllUnvalidated(checker)
	var diagnostics []Diagnostic
	add := func(finding pluginschema.Finding, promote bool) {
		diagnostic := pluginDiagnostic(finding)
		if finding.Unvalidated && promote {
			diagnostic.Severity = SeverityError
		}
		diagnostics = append(diagnostics, diagnostic)
	}
	for _, finding := range checker.CheckSettings(ctx, pluginSettingsFile(dirs), blocks) {
		// A block the plugin never receives, or whose plugin is for another
		// platform, can't be checked by installing anything here.
		promote := strict && (reportAll || (pluginRunsHere(finding.Plugin) && len(pluginschema.ProviderSettings(blocks[finding.Plugin])) > 0))
		add(finding, promote)
	}
	shipped := newShippedSections(catalogApps)
	addSection := func(app types.CrossPlatformApp, opt types.InstallOption, findings []pluginschema.Finding) {
		for _, finding := range findings {
			if _, listed := providers.Lookup(opt.Provider); finding.Unvalidated && !listed && opt.Provider != types.InstallMethodPlugin {
				if !reportAll || !providers.InstalledSkipped() || IsBuiltinInstallMethod(opt.Provider) {
					// A built-in method has no plugin. Any other name is reported
					// as an unknown or unchecked provider.
					continue
				}
			}
			if finding.Unvalidated && shipped.known(app.Name, opt) {
				continue
			}
			if finding.Unvalidated && !reportAll && (!opt.MatchesCurrentPlatform() || !pluginRunsHere(finding.Plugin)) {
				continue
			}
			add(finding, strict)
		}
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
					addSection(app, opt, checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.packages", command))
				}
				if command := strings.TrimSpace(opt.UninstallCommand()); command != "" {
					addSection(app, opt, checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.options.uninstall_command", command))
				}
				if command := strings.TrimSpace(opt.UpgradeCommand()); command != "" {
					addSection(app, opt, checker.CheckPluginCommand(ctx, file, app.Name, field+".plugin.options.upgrade_command", command))
				}
				continue
			}
			if len(opt.Config) > 0 && opt.Provider != "" {
				findings := checker.CheckProviderSection(ctx, file, app.Name, field+"."+opt.Provider, opt.Provider, opt.Config)
				if len(findings) > 0 && shipped.bundled(app.Name, opt) {
					// Nothing the user can fix here: the installed plugin is
					// older than this DevEx. It is updated when it is used.
					continue
				}
				addSection(app, opt, findings)
			}
		}
	}
	return diagnostics
}

// pluginRunsHere reports whether a plugin can run on this platform. Only a
// package manager's manifest says; any other plugin, or one whose manifest is
// not available, is assumed to.
func pluginRunsHere(plugin string) bool {
	name, isProvider := strings.CutPrefix(plugin, providers.PluginPrefix)
	if !isProvider {
		return true
	}
	provider, ok := providers.Lookup(name)
	if !ok {
		return true
	}
	family := types.CatalogOS()
	if family == "darwin" {
		family = providers.MacOS
	}
	if !InstallMethodSupportsPlatform(name, family) {
		return false
	}
	if family != providers.Linux || len(provider.Distributions) == 0 {
		return true
	}
	detected := types.CatalogPlatform()
	return slices.ContainsFunc(append([]string{detected.Distribution}, detected.DistributionLike...), func(id string) bool {
		return slices.Contains(provider.Distributions, strings.ToLower(id))
	})
}

// shippedSections looks up provider sections DevEx provides, so a section can
// be told from one the user wrote. The bundled files are read on first use.
type shippedSections struct {
	fromBinary  func() map[string]bool
	fromCatalog func() map[string]bool
}

func newShippedSections(catalogApps []types.CrossPlatformApp) *shippedSections {
	return &shippedSections{
		fromBinary: sync.OnceValue(func() map[string]bool {
			apps, err := bundledApplications()
			if err != nil {
				return nil
			}
			return sectionKeys(apps)
		}),
		fromCatalog: sync.OnceValue(func() map[string]bool { return sectionKeys(catalogApps) }),
	}
}

// bundled reports whether opt carries the provider section this binary ships
// for the application, unchanged.
func (s *shippedSections) bundled(name string, opt types.InstallOption) bool {
	key, ok := sectionKey(name, opt)
	return ok && s.fromBinary()[key]
}

// known is bundled, or the same for the registry's catalog.
func (s *shippedSections) known(name string, opt types.InstallOption) bool {
	key, ok := sectionKey(name, opt)
	return ok && (s.fromBinary()[key] || s.fromCatalog()[key])
}

func sectionKeys(apps []types.CrossPlatformApp) map[string]bool {
	keys := map[string]bool{}
	for _, app := range apps {
		for _, opt := range app.Install {
			if key, ok := sectionKey(app.Name, opt); ok {
				keys[key] = true
			}
		}
	}
	return keys
}

func sectionKey(name string, opt types.InstallOption) (string, bool) {
	if opt.Provider == "apt" {
		// Where a configuration is isn't part of what it says.
		opt = opt.Clone()
		types.SetAptKeyFileRoot(opt.Config, "")
	}
	section, err := json.Marshal(opt.Config)
	return strings.ToLower(name) + "\x00" + opt.Provider + "\x00" + string(section), err == nil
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
	diagnostics := ValidatePluginSections(ctx, checker, settings.Plugins, dirs, settings.GetAllApps(), nil, applicationSourceFiles(dirs), false)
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
