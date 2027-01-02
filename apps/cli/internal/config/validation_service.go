package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// Severity of a diagnostic.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	// SeverityInfo marks expected, informational findings (for example
	// install methods planned for other platforms). Infos never affect
	// validity and are not counted as warnings.
	SeverityInfo Severity = "info"
)

// Category is a stable, machine-readable diagnostic kind. Values are part of
// the JSON contract: add new ones, don't rename existing ones.
type Category string

const (
	CategorySchema               Category = "schema"
	CategoryInstallMethodUnknown Category = "install_method_unknown"
	// CategoryProviderUnchecked is a provider name the CLI could not check,
	// because no plugin manifest is available to list the providers.
	CategoryProviderUnchecked   Category = "provider_unchecked"
	CategoryDependencyCycle     Category = "dependency_cycle"
	CategoryApplicationConflict Category = "application_conflict"
	CategoryDependencyNative    Category = "dependency_native"
	// CategoryPluginSchema is a section that a plugin's own config schema
	// rejected.
	CategoryPluginSchema Category = "plugin_schema"
	// CategoryPluginUnvalidated is a section the CLI could not check, because
	// the plugin that owns its schema is not installed or could not be asked.
	// The section is kept, not dropped.
	CategoryPluginUnvalidated Category = "plugin_unvalidated"
)

// Diagnostic is one validation finding.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Category Category `json:"category"`
	File     string   `json:"file,omitempty"`
	Field    string   `json:"field,omitempty"`
	Message  string   `json:"message"`
}

// ValidationResult is the outcome of validating a configuration.
type ValidationResult struct {
	Valid       bool         `json:"valid"`
	Errors      int          `json:"errors"`
	Warnings    int          `json:"warnings"`
	Infos       int          `json:"infos"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Add records a diagnostic and updates the counts.
func (r *ValidationResult) Add(d Diagnostic) {
	r.Diagnostics = append(r.Diagnostics, d)
	switch d.Severity {
	case SeverityError:
		r.Errors++
	case SeverityWarning:
		r.Warnings++
	case SeverityInfo:
		r.Infos++
	}
	r.Valid = r.Errors == 0
}

// EffectiveConfigDirs returns the runtime precedence order, including the
// environment and machine layers.
func EffectiveConfigDirs(settings CrossPlatformSettings) []string {
	return EffectiveConfigDirsFor(settings, settings.GetEnvironment())
}

// EffectiveConfigDirsFor returns the configuration tiers for a named
// environment (profile).
func EffectiveConfigDirsFor(settings CrossPlatformSettings, env string) []string {
	tiers := ConfigTiersFor(settings, env)
	dirs := make([]string, 0, len(tiers))
	for _, tier := range tiers {
		dirs = append(dirs, tier.Dir)
	}
	return dirs
}

// ValidateConfig is the shared, read-only semantic validation entry point.
// strict promotes unknown schema keys to errors; malformed definitions always fail.
func ValidateConfig(ctx context.Context, settings CrossPlatformSettings, strict bool) (ValidationResult, error) {
	return ValidateConfigDirs(ctx, settings, EffectiveConfigDirs(settings), strict)
}

// ValidateConfigDirs validates an explicitly staged precedence stream.
func ValidateConfigDirs(ctx context.Context, settings CrossPlatformSettings, dirs []string, strict bool) (ValidationResult, error) {
	return validateConfigDirs(ctx, settings, dirs, ListedApplications{}, nil, strict)
}

// ListedApplications are the definitions in the applications list of the CLI
// config file, which override those in the configuration directories.
type ListedApplications struct {
	// File is the config file, as diagnostics name it.
	File string
	Apps []types.CrossPlatformApp
	// Malformed says that the list has an entry missing from Apps or refused by an
	// install, so its keys are checked even when Apps is empty.
	Malformed bool
}

// ValidateConfigWithCatalog is ValidateConfig for settings that load no
// catalog. catalogApps only answer the names a configuration refers to: they
// are not themselves validated, and don't conflict with a configured app.
// It also checks the folders of other machines, which ValidateConfig leaves
// out because an install doesn't use them.
func ValidateConfigWithCatalog(ctx context.Context, settings CrossPlatformSettings, listed ListedApplications, catalogApps []types.CrossPlatformApp, strict bool) (ValidationResult, error) {
	result, err := validateConfigDirs(ctx, settings, EffectiveConfigDirs(settings), listed, catalogApps, strict)
	if err != nil {
		return result, err
	}
	err = checkMachineFolders(ctx, settings, listed, catalogApps, strict, &result)
	return result, err
}

func validateConfigDirs(ctx context.Context, settings CrossPlatformSettings, dirs []string, listed ListedApplications, catalogApps []types.CrossPlatformApp, strict bool) (ValidationResult, error) {
	result := ValidationResult{Valid: true, Diagnostics: []Diagnostic{}}
	sources := map[string]string{}
	if userDir := settings.GetUserConfigDir(); slices.Contains(dirs, userDir) {
		if machine := MachineIn(userDir); machine.Err != nil {
			result.Add(Diagnostic{
				Severity: SeverityError, Category: CategorySchema,
				File: filepath.Join(userDir, MachinesDirectory), Message: machine.Err.Error(),
			})
		}
	}
	for i, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		validator := NewConfigValidator(settings.HomeDir, strict)
		// The first tier is the shipped configuration, whose security.yaml
		// applies until the user has one. The user's file is outside the tiers.
		if i > 0 {
			validator.checkSecurityPlace(dir)
		} else if filepath.Clean(dir) == devexpaths.ForHome(settings.HomeDir).Defaults() {
			userFile := security.UserSecurityConfigPath(settings.HomeDir)
			if _, err := os.Stat(userFile); !os.IsNotExist(err) {
				validator.validateSecurityFile(userFile)
			}
		}
		// Schema checks already look providers up: read the index within
		// ctx first. A load ctx stopped is returned as ctx.Err() below.
		validator.loadProviders = func() error { return providers.Load(ctx) }
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			_ = validator.validateEffectiveDirectory(dir, sources)
		} else if err != nil && !os.IsNotExist(err) {
			validator.addError(dir, "", "Unable to read configuration directory", err)
		}
		for _, e := range validator.GetErrors() {
			result.Add(fromValidationError(SeverityError, CategorySchema, e))
		}
		for _, e := range validator.GetWarnings() {
			result.Add(fromValidationError(SeverityWarning, CategorySchema, e))
		}
	}
	if len(listed.Apps) > 0 || listed.Malformed {
		validator := NewConfigValidator(settings.HomeDir, strict)
		validator.checkListedApplications(listed.File)
		for _, app := range listed.Apps {
			for i, opt := range app.Install {
				validator.checkPluginCommands(opt, listed.File, fmt.Sprintf("install[%d]", i))
			}
		}
		for _, e := range validator.GetErrors() {
			result.Add(fromValidationError(SeverityError, CategorySchema, e))
		}
		for _, e := range validator.GetWarnings() {
			result.Add(fromValidationError(SeverityWarning, CategorySchema, e))
		}
		for _, app := range listed.Apps {
			sources[strings.ToLower(app.Name)] = listed.File
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	loaded, loadErr := loadConfigDirs(settings.HomeDir, dirs, FileApplicationLoader{})
	if loadErr != nil {
		if result.Valid {
			result.Add(Diagnostic{Severity: SeverityError, Category: CategorySchema, Message: loadErr.Error()})
		}
		return result, nil
	}
	// The settings' definitions win, and their order comes first: planning
	// resolves shared package names in that order.
	configured := mergeApplications(settings.GetAllApps(), loaded.GetAllApps(), settings.GetAllApps(), listed.Apps)
	apps := mergeApplications(catalogApps, configured)
	catalogOnly := make(map[string]bool, len(catalogApps))
	for _, app := range catalogApps {
		catalogOnly[normalizeDepName(app.Name)] = true
	}
	for _, app := range configured {
		delete(catalogOnly, normalizeDepName(app.Name))
	}
	// Read the provider index within ctx before the graph looks providers
	// up, so a cancelled validation returns ctx's error instead of
	// reporting every provider as unknown.
	if slices.ContainsFunc(configured, func(app types.CrossPlatformApp) bool { return len(app.Install) > 0 }) {
		if err := providers.Load(ctx); err != nil {
			return result, err
		}
	}
	for _, e := range validateApplicationGraph(apps, catalogOnly) {
		category := CategoryInstallMethodUnknown
		if strings.Contains(e.Message, "dependency cycle") {
			category = CategoryDependencyCycle
		}
		if strings.Contains(e.Field, "conflicts[") {
			category = CategoryApplicationConflict
		}
		if strings.Contains(e.Field, "sandbox_prerequisites[") {
			category = CategorySchema
		}
		if path, ok := sources[strings.ToLower(e.File)]; ok {
			e.File = path
		}
		severity := SeverityError
		// Coexisting definitions are valid. Only the expanded selection can
		// decide whether both applications (and packages) will be installed.
		if category == CategoryApplicationConflict {
			severity = SeverityWarning
		}
		result.Add(fromValidationError(severity, category, e))
	}
	for _, d := range uncheckedProviders(configured, sources, strict) {
		result.Add(d)
	}
	for _, d := range applicationCapabilityWarnings(apps, sources, catalogOnly) {
		result.Add(d)
	}
	agentsFile := ""
	for _, dir := range dirs {
		candidate := filepath.Join(dir, "agents.yaml")
		if info, err := configoverlay.Stat(candidate); err == nil && !info.IsDir() {
			agentsFile = candidate
		}
	}
	agentsCfg := loaded.Agents
	if !agentsCfg.IsConfigured() && settings.Agents.IsConfigured() {
		agentsCfg = settings.Agents
	}
	for _, e := range ValidateAgentsConfig(agentsCfg, agentsFile) {
		result.Add(fromValidationError(SeverityError, CategorySchema, e))
	}
	// Sections plugins own are checked against the schemas they publish,
	// which needs an installed plugin to ask: configuration loading leaves
	// PluginSchemas unset and skips them.
	// Plugin blocks come from the tiers just read, because validation runs
	// before configuration is loaded into settings.
	pluginBlocks := loaded.Plugins
	if len(pluginBlocks) == 0 {
		pluginBlocks = settings.Plugins
	}
	for _, d := range ValidatePluginSections(ctx, settings.PluginSchemas, pluginBlocks, dirs, configured, catalogApps, sources, strict) {
		result.Add(d)
	}
	// A cancelled check looks like a plugin that could not be asked.
	return result, ctx.Err()
}

// uncheckedProviders reports each provider apps use, once, when no provider
// list is available. ClassifyInstallMethod then accepts every name, which strict
// validation must not pass; otherwise the missing catalog metadata warning is
// enough. While installed plugins are not being probed, it also reports each
// provider the registry index doesn't list: as a warning, or an error under
// strict.
func uncheckedProviders(apps []types.CrossPlatformApp, sources map[string]string, strict bool) []Diagnostic {
	noList := !providers.Known()
	skippedInstalled := providers.InstalledSkipped()
	if !skippedInstalled && (!noList || !strict) {
		return nil
	}
	severity := SeverityError
	if !strict {
		severity = SeverityWarning
	}
	var diagnostics []Diagnostic
	seen := map[string]bool{}
	for _, app := range apps {
		for i, opt := range app.Install {
			if opt.Provider == "" || seen[opt.Provider] || IsBuiltinInstallMethod(opt.Provider) {
				continue
			}
			if skippedInstalled {
				if _, ok := providers.Lookup(opt.Provider); ok {
					continue
				}
			}
			seen[opt.Provider] = true
			file := sources[strings.ToLower(app.Name)]
			if file == "" {
				file = app.Name
			}
			message := providers.Unchecked(opt.Provider).Error()
			if !noList {
				message = providers.UncheckedSkippedInstalled(opt.Provider).Error()
			}
			diagnostics = append(diagnostics, Diagnostic{
				Severity: severity,
				Category: CategoryProviderUnchecked,
				File:     file,
				Field:    fmt.Sprintf("install[%d].provider", i),
				Message:  message,
			})
		}
	}
	return diagnostics
}

// RequireValidConfig stops a mutation before it creates backups, state or files.
func RequireValidConfig(ctx context.Context, settings CrossPlatformSettings) error {
	return firstValidationError(ValidateConfig(ctx, settings, false))
}

// RequireValidUserConfig validates the definitions in the configuration tiers
// and the user's overrides. Catalog entries only resolve references. A partial
// plugin index cannot verify every provider in the catalog.
func RequireValidUserConfig(ctx context.Context, settings CrossPlatformSettings) error {
	var catalogApps []types.CrossPlatformApp
	if settings.Catalog != nil {
		catalogApps = settings.Catalog.Apps
		settings.Catalog = nil
	}
	return firstValidationError(validateConfigDirs(ctx, settings, EffectiveConfigDirs(settings), ListedApplications{}, catalogApps, false))
}

func firstValidationError(result ValidationResult, err error) error {
	if err != nil {
		return err
	}
	if !result.Valid {
		for _, d := range result.Diagnostics {
			if d.Severity == SeverityError {
				// A definition passed on the command line has no file.
				where := d.Field
				if d.File != "" {
					where = d.File + ": " + where
				}
				return fmt.Errorf("configuration validation failed: %s: %s", where, d.Message)
			}
		}
	}
	return nil
}

func fromValidationError(severity Severity, category Category, e ValidationError) Diagnostic {
	message := e.Message
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return Diagnostic{Severity: severity, Category: category, File: e.File, Field: e.Field, Message: message}
}

func applicationCapabilityWarnings(apps []types.CrossPlatformApp, sources map[string]string, catalogOnly map[string]bool) []Diagnostic {
	appNames := make(map[string]bool, len(apps))
	cmdOptions := make(map[string][]types.InstallOption, len(apps))
	for _, app := range apps {
		if key := normalizeDepName(app.Name); key != "" {
			appNames[key] = true
		}
		for _, opt := range app.Install {
			if strings.TrimSpace(opt.Provider) == "" {
				continue
			}
			for _, id := range types.DependencyIdentifiers(opt) {
				if key := normalizeDepName(id); key != "" {
					cmdOptions[key] = append(cmdOptions[key], opt)
				}
			}
		}
	}

	resolvesOnAnyHost := func(dep string, depOpts []types.InstallOption) bool {
		key := normalizeDepName(dep)
		if appNames[key] {
			return true
		}
		return shareHost(depOpts, cmdOptions[key])
	}

	var diagnostics []Diagnostic
	for _, app := range apps {
		if catalogOnly[normalizeDepName(app.Name)] {
			continue
		}
		file := sources[strings.ToLower(app.Name)]
		if file == "" {
			file = app.Name
		}
		for i, dependency := range app.DependsOn {
			if !resolvesOnAnyHost(dependency, app.Install) {
				diagnostics = append(diagnostics, Diagnostic{
					Severity: SeverityInfo,
					Category: CategoryDependencyNative,
					File:     file,
					Field:    fmt.Sprintf("depends_on[%d]", i),
					Message:  fmt.Sprintf("%q matches no application, package or tool in the catalog, so DevEx doesn't install it", dependency),
				})
			}
		}
		for i, opt := range app.Install {
			field := fmt.Sprintf("install[%d]", i)
			depOpts := []types.InstallOption{opt}
			for j, dependency := range opt.DependsOn {
				if !resolvesOnAnyHost(dependency, depOpts) {
					diagnostics = append(diagnostics, Diagnostic{
						Severity: SeverityInfo,
						Category: CategoryDependencyNative,
						File:     file,
						Field:    fmt.Sprintf("%s.depends_on[%d]", field, j),
						Message:  fmt.Sprintf("%q matches no application, package or tool in the catalog, so DevEx doesn't install it", dependency),
					})
				}
			}
		}
	}
	return diagnostics
}
